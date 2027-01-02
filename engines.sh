# engines.sh <dist-label> [views] [widths]
cd $TMPDIR/t2/prod; D=$1; export VIEWS=${2:-done,open} WIDTHS=${3:-1440,390}
ENGINE=chromium SCRIPT=cells.mjs bash draw.sh $D-cr $PWD/dist-$D 250 2>&1 | grep -v "^dispatch proxy" | cut -c1-420
ENGINE=webkit PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/tmp/pw SCRIPT=cells.mjs bash draw.sh $D-wk $PWD/dist-$D 250 2>&1 | grep -v "^dispatch proxy" | cut -c1-420
for v in ${VIEWS//,/ }; do for w in ${WIDTHS//,/ }; do echo "== $v $w, chromium -> webkit"; python3 -I cellsdiff.py cells-$D-cr-$v-$w.json cells-$D-wk-$v-$w.json; done; done
