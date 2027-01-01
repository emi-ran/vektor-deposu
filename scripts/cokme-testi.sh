#!/usr/bin/env bash
# T2 ve T3 çökme testleri (Efe Can Turan).
#
#   bash scripts/cokme-testi.sh        ikisini de çalıştırır
#   bash scripts/cokme-testi.sh t2     yalnızca birini çalıştırır (t2 ya da t3)
#
# Hocanın 20 sorusunu dosyadan vermek için (her satırda bir soru):
#   T2_SORULAR=sorular.txt bash scripts/cokme-testi.sh t2
#
# Testler "cokme-testi" adlı ayrı bir Compose projesinde, boş disklerle çalışır.
# Normal kümeye (vektor-deposu) dokunulmaz. İkisi de geçerse çıkış kodu 0'dır.
set -uo pipefail
export LC_ALL=C # sort ve comm aynı sıralamayı kullansın
cd "$(dirname "$0")/.."

BAGLANTI=4 # aynı anda açılan istemci bağlantısı
NEDEN=""   # test kalırsa sebebi
GECICI=$(mktemp -d)

# docker compose bu değişkenleri kendiliğinden okur ve .env'deki değerlerin yerine kullanır.
export COMPOSE_PROJECT_NAME=cokme-testi
export COMPOSE_FILE=docker-compose.yml:$GECICI/ek.yml
export DUGUM_SAYISI=5 DEPO=disk EMBEDDER=sahte-embedder URETICI=

# KOPYA ve YERLESIM .env'den okunmadığı için koordinatöre bu ek dosyayla verilir.
# Portlar kapatılır; komutlar konteynerin içinden gönderilir.
cat >"$GECICI/ek.yml" <<'EOF'
services:
  koordinator:
    environment:
      KOPYA: "2"
      YERLESIM: shard
    ports: !reset []
EOF

# ---------------------------------------------------------------- küme

kume_kapat() { docker compose down -v >>"$GECICI/docker.log" 2>&1; }
trap 'kume_kapat; rm -rf "$GECICI"' EXIT

# Boş bir küme açar, 5 düğümün CANLI olmasını bekler.
kume_kur() {
    echo "  küme kuruluyor"
    kume_kapat
    if ! docker compose up --build -d koordinator dugum >>"$GECICI/docker.log" 2>&1; then
        tail -5 "$GECICI/docker.log"
        NEDEN="küme başlatılamadı"
        return 1
    fi
    bekle 120 canli_dugum_sayisi_5 || { NEDEN="5 düğüm CANLI olmadı"; return 1; }
}

# Standart girdideki komutları tek bağlantıdan koordinatöre gönderir, cevapları basar.
koordinatore() {
    { cat; echo QUIT; } |
        timeout 600 docker compose exec -T koordinator nc -N 127.0.0.1 7000
}

stats() { echo STATS | koordinatore; }

# STATS satırı: DUGUM <no> <adres> <CANLI|OLU> <kayıt sayısı>
dugum_durumu() { stats | awk -v no="$1" '$1 == "DUGUM" && $2 == no { print $4 }'; }
canli_dugum_sayisi_5() { [[ $(stats | grep -c ' CANLI ') == 5 ]]; }
dugum_canli() { [[ $(dugum_durumu "$1") == CANLI ]]; }
dugum_olu() { [[ $(dugum_durumu "$1") == OLU ]]; }

# bekle <saniye> <komut>: komut başarılı olana kadar tekrar dener, süre dolarsa 1 döner.
bekle() {
    local bitis=$((SECONDS + $1))
    shift
    until "$@"; do
        ((SECONDS < bitis)) || return 1
        sleep 0.2
    done
}

# ---------------------------------------------------------------- kayıtlar

# kayit_uret <ilk id> <adet>: "id<TAB>metin" satırları. Her çalıştırmada aynı metinler çıkar.
kayit_uret() {
    awk -v ilk="$1" -v adet="$2" 'BEGIN {
        split("Demirci,Genç çoban,Kayıkçı,Köyün ebesi,Küçük kız", kim, ",")
        split("limanda,pazar yerinde,eski kulede,dağ yolunda", nerede, ",")
        split("üç altın,eski bir harita,yeşil bir şal", ne, ",")
        for (i = 0; i < adet; i++)
            printf "%d\t%s %d. gün %s %s buldu.\n",
                ilk + i, kim[i % 5 + 1], i, nerede[i % 4 + 1], ne[i % 3 + 1]
    }'
}

# komutlari_gonder <dosya>: satırları sırayla 4 parçaya dağıtır, her parçayı ayrı bir
# bağlantıdan aynı anda gönderir. Cevaplar dosya.parca.aa.cevap gibi dosyalara yazılır.
komutlari_gonder() {
    local parca
    split -n "r/$BAGLANTI" "$1" "$1.parca."
    for parca in "$1".parca.??; do
        koordinatore <"$parca" >"$parca.cevap" &
    done
    wait
}

# cevaplari_esle <dosya>: "komut<TAB>cevap" satırları. Bir bağlantıda cevaplar komutlarla
# aynı sırada gelir; bu yüzden n. cevap n. komutundur. Gelmeyen cevabın yeri boş kalır.
cevaplari_esle() {
    local parca
    for parca in "$1".parca.??; do
        paste "$parca" <(grep -v '^BYE$' "$parca.cevap")
    done
}

# onaylanan_kayitlar <dosya>: OK almış ADD'leri yine "id<TAB>metin" olarak basar.
onaylanan_kayitlar() {
    cevaplari_esle "$1" | sed -n 's/^ADD \([0-9]*\) \(.*\)\tOK$/\1\t\2/p'
}

# hepsi_okunuyor <kayıt dosyası>: her kaydı GET ile okur, metni birebir karşılaştırır.
hepsi_okunuyor() {
    local get=$GECICI/get hatali
    rm -f "$get".*
    cut -f1 "$1" | sed 's/^/GET /' >"$get.komut"
    komutlari_gonder "$get.komut"
    cevaplari_esle "$get.komut" | sort >"$get.gelen"
    sed 's/^/GET /; s/\t/\tTEXT /' "$1" | sort >"$get.beklenen"
    # comm -23: beklenip gelmeyen satırlar, yani eksik ya da yanlış okunan kayıtlar
    comm -23 "$get.beklenen" "$get.gelen" >"$get.hatali"
    hatali=$(wc -l <"$get.hatali")
    echo "  GET: $(($(wc -l <"$1") - hatali))/$(wc -l <"$1") doğru"
    ((hatali == 0)) && return
    NEDEN="$hatali kayıt okunamadı: $(head -3 "$get.hatali" | cut -f1 | tr '\n' ' ')"
    return 1
}

# ---------------------------------------------------------------- T2

# 10.000 kayıt × 2 kopya / 5 düğüm = ortalama 4.000; ölçüt ±%20, yani 3.200–4.800.
dagilim_uygun() {
    stats >"$GECICI/stats"
    awk '$1 == "DUGUM"  { kopya += $5; if ($5 < 3200 || $5 > 4800) aralik_disi = 1 }
         $1 == "TOPLAM" { katalog = $2 }
         END { exit !(kopya == 20000 && katalog == 10000 && !aralik_disi) }' "$GECICI/stats"
}

# 20 soruyu basar: T2_SORULAR verildiyse dosyadan, verilmediyse kendi sabit sorularımız.
sorulari_hazirla() {
    if [[ -n ${T2_SORULAR:-} ]]; then
        # boş satırlar, # ile başlayanlar ve TAB'dan sonrası (beklenen cevap) atılır
        sed 's/\r$//; s/\t.*//; /^#/d; /^$/d' "$T2_SORULAR"
    else
        for i in {1..20}; do echo "Genç çoban $((i * 7)). gün pazar yerinde ne buldu?"; done
    fi
}

# ask_sor <katılım> <çıktı>: 20 soruyu ASK 10 ile sorar, sonuç satırlarını çıktıya yazar.
# Her cevabın başlığı "RESULTS 10 <katılım>" olmalıdır (ör. 5/5: beş düğüm de cevap verdi).
ask_sor() {
    sed 's/^/ASK 10 /' "$GECICI/sorular" | koordinatore | grep -v '^BYE$' >"$GECICI/ask"
    grep -v '^RESULTS ' "$GECICI/ask" >"$2"
    [[ $(grep -c "^RESULTS 10 $1\$" "$GECICI/ask") == 20 && $(wc -l <"$2") == 200 ]]
}

t2() {
    local kayitlar=$GECICI/t2.kayit add=$GECICI/t2.add onay
    local no=$((RANDOM % 5 + 1))

    sorulari_hazirla >"$GECICI/sorular"
    [[ $(wc -l <"$GECICI/sorular") == 20 ]] || { NEDEN="20 soru bulunamadı"; return 1; }
    kume_kur || return 1

    echo "  10.000 ADD gönderiliyor"
    kayit_uret 1 10000 >"$kayitlar"
    sed 's/^/ADD /; s/\t/ /' "$kayitlar" >"$add"
    komutlari_gonder "$add"
    onay=$(onaylanan_kayitlar "$add" | wc -l)
    echo "  ADD: $onay/10000 OK"
    ((onay == 10000)) || { NEDEN="yalnızca $onay ADD OK aldı"; return 1; }

    # Kayıt sayıları 2 saniyede bir kalp atışıyla geldiği için biraz beklenir.
    bekle 15 dagilim_uygun || { NEDEN="dağılım ölçüte uymuyor"; return 1; }
    echo "  dağılım: $(awk '$1 == "DUGUM" { printf "%s ", $5 }' "$GECICI/stats")"

    ask_sor 5/5 "$GECICI/ask.once" || { NEDEN="çökmeden önce ASK cevapları eksik"; return 1; }

    echo "  dugum-$no kill -9 ile öldürülüyor"
    docker kill -s KILL "cokme-testi-dugum-$no" >/dev/null
    bekle 30 dugum_olu "$no" || { NEDEN="dugum-$no OLU görünmedi"; return 1; }

    hepsi_okunuyor "$kayitlar" || return 1
    ask_sor 4/4 "$GECICI/ask.sonra" || { NEDEN="çökmeden sonra ASK cevapları eksik"; return 1; }
    cmp -s "$GECICI/ask.once" "$GECICI/ask.sonra" || { NEDEN="ASK sonuçları değişti"; return 1; }
    echo "  ASK: 20 sorunun sonuçları aynı (5/5 → 4/4)"
}

# ---------------------------------------------------------------- T3

ilk_onaylar_geldi() { [[ -n $(onaylanan_kayitlar "$1" 2>/dev/null | head -1) ]]; }

t3() {
    local add=$GECICI/t3.add onaylanan=$GECICI/t3.onaylanan once=$GECICI/t3.once
    local no=$((RANDOM % 5 + 1)) yuk diger
    local konteyner=cokme-testi-dugum-$no

    kume_kur || return 1

    echo "  8.000 ADD arka planda gönderiliyor"
    kayit_uret 1 8000 | sed 's/^/ADD /; s/\t/ /' >"$add"
    komutlari_gonder "$add" &
    yuk=$!
    bekle 120 ilk_onaylar_geldi "$add" || { NEDEN="yük başlamadı"; return 1; }

    onaylanan_kayitlar "$add" >"$once" # çökmeden önce OK almış kayıtlar
    docker kill -s KILL "$konteyner" >/dev/null
    # kill -0 süreci öldürmez, yalnızca hâlâ çalışıyor mu diye bakar
    kill -0 "$yuk" 2>/dev/null || { NEDEN="yük, düğüm ölmeden bitti"; return 1; }
    echo "  dugum-$no yük sürerken öldürüldü ($(wc -l <"$once") OK alınmıştı)"

    # OLU görünmeden açılırsa koordinatör düğüme yeni bir kimlik verebilir.
    bekle 30 dugum_olu "$no" || { NEDEN="dugum-$no OLU görünmedi"; return 1; }
    docker start "$konteyner" >/dev/null
    bekle 60 dugum_canli "$no" || { NEDEN="dugum-$no geri gelmedi"; return 1; }
    echo "  dugum-$no yeniden CANLI"

    wait "$yuk"
    onaylanan_kayitlar "$add" >"$onaylanan"
    echo "  ADD: $(wc -l <"$onaylanan")/8000 OK"
    hepsi_okunuyor "$onaylanan" || return 1

    # Aynı kimlik: düğüm iki kez aynı numarayla katılmış ve kümede 6. düğüm oluşmamış olmalı.
    [[ $(docker logs "$konteyner" 2>&1 | grep -c "kümeye katıldı: dugum-$no,") == 2 &&
        $(stats | grep -c '^DUGUM ') == 5 ]] || { NEDEN="dugum-$no kimliği değişti"; return 1; }

    # Yukarıdaki GET'ler öbür kopyadan da gelmiş olabilir. Geri gelen düğümün kendi verisini
    # sınamak için diğer dört düğüm öldürülür ve eski kayıtları yalnızca ondan okunur.
    for diger in 1 2 3 4 5; do
        ((diger == no)) || docker kill -s KILL "cokme-testi-dugum-$diger" >/dev/null
    done
    for diger in 1 2 3 4 5; do
        ((diger == no)) || bekle 30 dugum_olu "$diger" ||
            { NEDEN="dugum-$diger OLU görünmedi"; return 1; }
    done
    # katalog.log satırı: id shard 2 düğüm1 düğüm2 crc. İlk awk kuralı bu düğümde kopyası
    # olan id'leri toplar; ikincisi çökmeden önceki kayıtlardan bunları seçer.
    docker compose exec -T koordinator cat /veri/katalog.log >"$GECICI/katalog"
    awk -v no="$no" 'NR == FNR { if ($4 == no || $5 == no) bu_dugumde[$1]; next }
                     $1 in bu_dugumde' "$GECICI/katalog" "$once" >"$GECICI/t3.eski"
    [[ -s $GECICI/t3.eski ]] || { NEDEN="dugum-$no üzerinde eski kayıt yok"; return 1; }
    echo "  çökmeden önceki kayıtlar yalnızca dugum-$no üzerinden okunuyor"
    hepsi_okunuyor "$GECICI/t3.eski"
}

# ---------------------------------------------------------------- çalıştırma

[[ $# -gt 0 ]] || set -- t2 t3
cikis=0
for test in "$@"; do
    case $test in
    t2) baslik="T2 (1 düğüm kill -9, 10.000 GET + 20 ASK)" ;;
    t3) baslik="T3 (yük altında kill -9 ve yeniden başlatma)" ;;
    *) echo "kullanım: bash scripts/cokme-testi.sh [t2] [t3]" >&2; exit 2 ;;
    esac
    echo "$baslik"
    if "$test"; then
        echo "$baslik: GECTI"
    else
        echo "$baslik: KALDI ($NEDEN)"
        cikis=1
    fi
done
exit $cikis
