package dugum

// DiskDepo her kayıt için aynı sırada iki dosyaya ekleme yapar.
// metin.dat: ID (8), uzunluk (4), CRC32 (4) ve değişken uzunlukta metin.
// vektor.dat: ID (8) ve 384 float32 (1536 bayt). Sayılar little-endian.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"

	"vektordeposu/vektor"
)

const (
	metinBaslik = 16
	vektorKayit = 8 + vektor.Bayt
	// Bu kayıt sayısıyla her parça 4, 16 ve 64 KiB sayfa sınırında başlar.
	parcaKayit = 32_768
	parcaBayt  = parcaKayit * vektorKayit
)

// Her eşlemenin bir depo referansı ve okuyucu başına bir referansı vardır.
// Sayaçlar d.mu altında güncellenir. Eşlenmiş baytlar salt okunurdur.
type vektorParcasi struct {
	veri     []byte
	referans int
}

func (p *vektorParcasi) birak() error {
	p.referans--
	if p.referans != 0 {
		return nil
	}
	return unix.Munmap(p.veri)
}

type metinKonumu struct {
	ofset   int64 // Metnin ilk baytı, başlıktan sonra.
	uzunluk uint32
	crc     uint32
}

type DiskDepo struct {
	mu            sync.RWMutex
	metin, vektor *os.File
	indeks        map[uint64]metinKonumu
	son           int64 // metin.dat içindeki ilk boş ofset
	yazmaHatasi   error
	parcalar      []*vektorParcasi
	kapali        bool
}

// Go'nun File.Sync metodu macOS'ta F_FULLFSYNC (ENOTSUP durumunda
// fsync), Linux'ta fsync çağırır.
func kaliciYap(f *os.File) error {
	return f.Sync()
}

// Tek dosya kayıpsa onu boş oluşturmak kurtarmada diğer dosyayı da
// sıfırlayabilir. İlk açılışta iki dosyanın da eksik olması normaldir.
func dosyalariKontrolEt(metinYolu, vektorYolu string) error {
	metin, err := os.Stat(metinYolu)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	vektor, err := os.Stat(vektorYolu)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if metin == nil && vektor != nil && vektor.Size() > 0 {
		return errors.New("metin.dat eksik, vektor.dat korunuyor")
	}
	if vektor == nil && metin != nil && metin.Size() > 0 {
		return errors.New("vektor.dat eksik, metin.dat korunuyor")
	}
	return nil
}

func AcDiskDepo(klasor string) (*DiskDepo, error) {
	if err := os.MkdirAll(klasor, 0o755); err != nil {
		return nil, err
	}
	metinYolu := filepath.Join(klasor, "metin.dat")
	vektorYolu := filepath.Join(klasor, "vektor.dat")
	if err := dosyalariKontrolEt(metinYolu, vektorYolu); err != nil {
		return nil, err
	}
	const kip = os.O_CREATE | os.O_RDWR | os.O_APPEND
	metinDosyasi, err := os.OpenFile(metinYolu, kip, 0o600)
	if err != nil {
		return nil, err
	}
	vektorDosyasi, err := os.OpenFile(vektorYolu, kip, 0o600)
	if err != nil {
		metinDosyasi.Close()
		return nil, err
	}
	d := &DiskDepo{metin: metinDosyasi, vektor: vektorDosyasi, indeks: make(map[uint64]metinKonumu)}
	// Yeni dosya adlarını da kalıcı kıl. Önceki açılış yarıda kalmış
	// olabileceğinden iki dosya da mevcut olsa bile klasörü eşitle.
	dizin, err := os.Open(klasor)
	if err != nil {
		return nil, errors.Join(err, d.Kapat())
	}
	if err := errors.Join(kaliciYap(dizin), dizin.Close()); err != nil {
		return nil, errors.Join(fmt.Errorf("veri klasörü eşitlenemedi: %w", err), d.Kapat())
	}
	if err := d.indeksiKur(); err != nil {
		return nil, errors.Join(err, d.Kapat())
	}
	if err := d.eslemeyiGuncelle(); err != nil {
		return nil, errors.Join(err, d.Kapat())
	}
	return d, nil
}

// Açılışta ve her yeni okuma öncesinde, yalnızca kalıcı kayıtları eşle.
// Böylece iki okuma arasındaki yazmalar tek güncellemede görünür olur.
// Çağıran d.mu yazma kilidini tutar veya depo henüz paylaşılmamıştır.
func (d *DiskDepo) eslemeyiGuncelle() error {
	toplam := int64(len(d.indeks)) * vektorKayit
	i := len(d.parcalar)
	if i > 0 && len(d.parcalar[i-1].veri) < parcaBayt {
		i--
	}
	for ofset := int64(i) * parcaBayt; ofset < toplam; ofset += parcaBayt {
		boy := int(min(toplam-ofset, int64(parcaBayt)))
		if i < len(d.parcalar) && len(d.parcalar[i].veri) == boy {
			return nil
		}
		veri, err := unix.Mmap(int(d.vektor.Fd()), ofset, boy, unix.PROT_READ, unix.MAP_SHARED)
		if err != nil {
			return fmt.Errorf("vektor.dat mmap (ofset %d): %w", ofset, err)
		}
		yeni := &vektorParcasi{veri: veri, referans: 1}
		if i == len(d.parcalar) {
			d.parcalar = append(d.parcalar, yeni)
		} else {
			eski := d.parcalar[i]
			d.parcalar[i] = yeni
			if err := eski.birak(); err != nil {
				return err
			}
		}
		i++
	}
	return nil
}

// parcalariAl sabit bir görünüm döndürür. Okuyucu kilit tutmadan tarar
// ve işi bittiğinde dönen bırakma fonksiyonunu bir kez çağırır.
func (d *DiskDepo) parcalariAl() ([][]byte, func() error, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kapali {
		return nil, nil, os.ErrClosed
	}
	if err := d.eslemeyiGuncelle(); err != nil {
		return nil, nil, err
	}
	parcalar := append([]*vektorParcasi(nil), d.parcalar...)
	gorunum := make([][]byte, len(parcalar))
	for i, p := range parcalar {
		p.referans++
		gorunum[i] = p.veri
	}
	// Aynı okur sayacı yanlışlıkla iki kez düşürmesin.
	birak := sync.OnceValue(func() error {
		d.mu.Lock()
		defer d.mu.Unlock()
		return parcalariBirak(parcalar)
	})
	return gorunum, birak, nil
}

func parcalariBirak(parcalar []*vektorParcasi) error {
	var hata error
	for _, p := range parcalar {
		hata = errors.Join(hata, p.birak())
	}
	return hata
}

// Yalnızca aynı sıradaki tam metin-vektör çiftlerini kabul et.
// Ortadaki bozulmalarda sonraki kayıtları silmeden açılışı durdur.
func (d *DiskDepo) indeksiKur() error {
	metinBilgi, err := d.metin.Stat()
	if err != nil {
		return err
	}
	vektorBilgi, err := d.vektor.Stat()
	if err != nil {
		return err
	}
	var baslik [metinBaslik]byte
	var kimlik [8]byte
	var vektorOfset int64
	tampon := make([]byte, 32*1024)
	crc := crc32.NewIEEE()
	for vektorOfset+vektorKayit <= vektorBilgi.Size() && d.son+metinBaslik <= metinBilgi.Size() {
		if _, err := d.metin.ReadAt(baslik[:], d.son); err != nil {
			return err
		}
		if _, err := d.vektor.ReadAt(kimlik[:], vektorOfset); err != nil {
			return err
		}
		id := binary.LittleEndian.Uint64(baslik[:8])
		uzunluk := binary.LittleEndian.Uint32(baslik[8:12])
		son := d.son + metinBaslik + int64(uzunluk)
		// Yalnızca iki dosyada da son kayıt olduğu kesinse bozuk çifti at.
		// Ortada bir hata varsa sonraki sağlam kayıtları silmemeliyiz.
		sonCift := son == metinBilgi.Size() && vektorOfset+vektorKayit == vektorBilgi.Size()
		if id != binary.LittleEndian.Uint64(kimlik[:]) {
			if sonCift {
				break
			}
			return fmt.Errorf("metin ve vektör ID uyuşmazlığı: metin ofseti %d", d.son)
		}
		if _, varMi := d.indeks[id]; varMi {
			if sonCift {
				break
			}
			return fmt.Errorf("tekrarlanan kayıt: %d", id)
		}
		konum := metinKonumu{
			ofset:   d.son + metinBaslik,
			uzunluk: uzunluk,
			crc:     binary.LittleEndian.Uint32(baslik[12:]),
		}
		if son > metinBilgi.Size() {
			if vektorOfset+vektorKayit < vektorBilgi.Size() {
				return fmt.Errorf("geçersiz metin uzunluğu: id %d", id)
			}
			break
		}
		crc.Reset()
		n, err := io.CopyBuffer(crc, io.NewSectionReader(d.metin, konum.ofset, int64(konum.uzunluk)), tampon)
		if err != nil {
			return err
		}
		if n != int64(konum.uzunluk) {
			return io.ErrUnexpectedEOF
		}
		if crc.Sum32() != konum.crc {
			if son < metinBilgi.Size() || vektorOfset+vektorKayit < vektorBilgi.Size() {
				return fmt.Errorf("metin CRC hatası: id %d", id)
			}
			break
		}
		d.indeks[id] = konum
		d.son = son
		vektorOfset += vektorKayit
	}
	// Önce vektörü kes. Kurtarma da yarıda kalırsa metin yine önde olur.
	if vektorOfset != vektorBilgi.Size() {
		if err := kuyruguKes(d.vektor, vektorOfset); err != nil {
			return err
		}
	}
	if d.son != metinBilgi.Size() {
		return kuyruguKes(d.metin, d.son)
	}
	return nil
}

func kuyruguKes(f *os.File, son int64) error {
	if err := f.Truncate(son); err != nil {
		return err
	}
	return kaliciYap(f)
}

func ekleVeEsitle(f *os.File, kayit []byte) error {
	if _, err := f.Write(kayit); err != nil {
		return err
	}
	return kaliciYap(f)
}

func (d *DiskDepo) Kaydet(id uint64, metin string, vektorVerisi []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kapali {
		return os.ErrClosed
	}
	// Koordinatör aynı isteği tekrar gönderirse ikinci bir kopya yazma.
	if _, varMi := d.indeks[id]; varMi {
		return nil
	}
	// Yarım yazılmış olabilecek bir kaydın arkasına yeni kayıt ekleme.
	if d.yazmaHatasi != nil {
		return d.yazmaHatasi
	}
	if len(vektorVerisi) != vektor.Bayt {
		return vektor.ErrBoyut
	}
	if uint64(len(metin)) > uint64(^uint32(0)) {
		return errors.New("metin uzunluğu uint32 sınırını aşıyor")
	}

	metinKaydi := make([]byte, metinBaslik+len(metin))
	copy(metinKaydi[metinBaslik:], metin)
	crc := crc32.ChecksumIEEE(metinKaydi[metinBaslik:])
	binary.LittleEndian.PutUint64(metinKaydi[:8], id)
	binary.LittleEndian.PutUint32(metinKaydi[8:12], uint32(len(metin)))
	binary.LittleEndian.PutUint32(metinKaydi[12:16], crc)

	var vektorKaydi [vektorKayit]byte
	binary.LittleEndian.PutUint64(vektorKaydi[:8], id)
	copy(vektorKaydi[8:], vektorVerisi)

	// Önce metin, sonra vektör diske ulaşır. Arada çökme olursa
	// açılışta vektörü olmayan son metin kesilir.
	if err := ekleVeEsitle(d.metin, metinKaydi); err != nil {
		d.yazmaHatasi = err
		return err
	}
	if err := ekleVeEsitle(d.vektor, vektorKaydi[:]); err != nil {
		d.yazmaHatasi = err
		return err
	}
	// İki fsync de başarılı olana kadar kayıt okurlara görünmez.
	d.indeks[id] = metinKonumu{ofset: d.son + metinBaslik, uzunluk: uint32(len(metin)), crc: crc}
	d.son += int64(len(metinKaydi))
	return nil
}

func (d *DiskDepo) Getir(id uint64) (string, bool, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.kapali {
		return "", false, os.ErrClosed
	}
	konum, ok := d.indeks[id]
	if !ok {
		return "", false, nil
	}
	// ReadAt, pread ile dosyanın ortak konumunu değiştirmeden okur.
	kayit := make([]byte, metinBaslik+int(konum.uzunluk))
	if _, err := d.metin.ReadAt(kayit, konum.ofset-metinBaslik); err != nil {
		return "", false, err
	}
	if binary.LittleEndian.Uint64(kayit[:8]) != id || binary.LittleEndian.Uint32(kayit[8:12]) != konum.uzunluk {
		return "", false, fmt.Errorf("metin başlığı hatalı: id %d", id)
	}
	metin := kayit[metinBaslik:]
	if binary.LittleEndian.Uint32(kayit[12:16]) != konum.crc || crc32.ChecksumIEEE(metin) != konum.crc {
		return "", false, fmt.Errorf("metin CRC hatası: id %d", id)
	}
	return string(metin), true, nil
}

func (d *DiskDepo) Ara(sorgu []float32, k int) (sonuclar []vektor.Sonuc, hata error) {
	if len(sorgu) != vektor.Boyut {
		return nil, vektor.ErrBoyut
	}
	if k <= 0 {
		return nil, errors.New("k pozitif olmalıdır")
	}

	// Kilit yalnızca parçaları alırken tutulur. Tarama sürerken Kaydet
	// dosyaya ekleyebilir. Eski eşleme son okur bırakana kadar geçerlidir.
	parcalar, birak, err := d.parcalariAl()
	if err != nil {
		return nil, err
	}
	defer func() { hata = errors.Join(hata, birak()) }()

	var adaylar []vektor.Sonuc
	for _, parca := range parcalar {
		puanlar := make([]vektor.Sonuc, 0, len(parca)/vektorKayit)
		for ofset := 0; ofset < len(parca); ofset += vektorKayit {
			kayit := parca[ofset : ofset+vektorKayit]
			id := binary.LittleEndian.Uint64(kayit[:8])
			sayilar, err := vektor.Coz(kayit[8:])
			if err != nil {
				return nil, err
			}
			skor := vektor.IcCarpim(sorgu, sayilar)
			puanlar = append(puanlar, vektor.Sonuc{ID: id, Skor: skor})
		}
		// Parçada önünde k kayıt varsa tüm sonuçlarda da en az k kayıt önündedir.
		adaylar = append(adaylar, vektor.EnIyiK(puanlar, k)...)
	}

	// Her kayıt için diskten metin okumak yerine yalnızca kazananları oku.
	sonuclar = vektor.EnIyiK(adaylar, k)
	for i, sonuc := range sonuclar {
		metin, bulundu, err := d.Getir(sonuc.ID)
		if err != nil {
			return nil, err
		}
		if !bulundu {
			return nil, fmt.Errorf("vektörün metni bulunamadı: id %d", sonuc.ID)
		}
		sonuclar[i].Metin = metin
	}
	return sonuclar, nil
}

func (d *DiskDepo) Sayi() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return len(d.indeks)
}

func (d *DiskDepo) Kapat() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kapali {
		return os.ErrClosed
	}
	d.kapali = true
	err := parcalariBirak(d.parcalar)
	d.parcalar = nil
	return errors.Join(err, d.metin.Close(), d.vektor.Close())
}
