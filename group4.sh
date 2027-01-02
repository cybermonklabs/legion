# group4.sh <label> <dist> <plan|rows>: waits for the build, then the looks in WebKit
cd $TMPDIR/t2/prod; L=$1 D=$2; for n in $(seq 600); do [ -f $D/COMMIT ] && break; sleep 1; done; echo "build $(cut -c1-12 $D/COMMIT)"
wk() { ENGINE=webkit PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/tmp/pw SCRIPT=$1 bash draw.sh $L-wk $D ${2:-200} 2>&1 | grep -v '^dispatch proxy\|pid=\|^exit 0' | cut -c1-1300; }
if [ $3 = plan ]; then TOUCH=1 WIDTHS=390 wk plan.mjs; TOUCH=0 WIDTHS=1440 wk plan.mjs; TOUCH=1 WIDTHS=820 wk plan.mjs; TOUCH=1 WIDTHS=390 QUERY='&sort=title' wk plan.mjs; fi
if [ $3 = rows ]; then bash join.sh $L $D; echo "## taps at the parent's key"; TOUCH=1 WIDTHS=390 ROWS=6 wk l20.mjs; echo "## against the last build"; python3 -I joindiff.py $L-wk; fi; date -u +%T
