export MJ_PACKAGE=$PWD
bash mj-run/mkcopy.sh /tmp/w && cp mj-run/wide.ts /tmp/w/ && cd /tmp/w && sha256sum src/native/mailbox.ts test/native/mailbox-order*.ts | cut -c1-16,65-
for n in $(seq 0 13); do case $((n % 3)) in 0) s=60;; 1) s=24;; *) s=12;; esac; echo "mailbox $((40000000 + n * 1000000)) $s 900000"; done | xargs -P 14 -L1 bun wide.ts > /tmp/wide.txt 2>&1
grep "^PLAYED\|rror" /tmp/wide.txt; echo "finds $(grep -c '^FIND' /tmp/wide.txt)"; grep -A1 "^FIND" /tmp/wide.txt | head -40
