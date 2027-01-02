# nexthead.sh <label>: the looks at dist-$1, in the architect's order
cd $TMPDIR/t2/prod; L=$1; D=$PWD/dist-$1; CR=/legion/scratch/cache/ms-playwright; WK=/legion/scratch/tmp/pw
go() { ENGINE=$1 PLAYWRIGHT_BROWSERS_PATH=$([ $1 = webkit ] && echo $WK || echo $CR) SCRIPT=$2 bash draw.sh $L-$([ $1 = webkit ] && echo wk || echo cr)$3 $D ${4:-250} 2>&1 | grep -v "^dispatch proxy\|^exit 0\|pid=" | cut -c1-${5:-2100}; }
case $2 in
 rows) for e in webkit chromium; do echo "## $e, INFRA's 577 rows"; WIDTHS=390 go $e l12.mjs; echo "## $e, ten-letter project on the parent's key"; PARENT=long MOST=120 WIDTHS=390 go $e l12.mjs -p; echo "## $e, ten letters on both keys"; KEYS=long PARENT=long MOST=120 WIDTHS=390 go $e l12.mjs -kp; done; for e in webkit chromium; do echo "## $e 1440"; WIDTHS=1440 go $e l12.mjs -d; done;;
 names) for e in webkit chromium; do echo "## $e"; SLOW=1200 go $e l14.mjs "" 290 430; done;;
 picked) for e in webkit chromium; do echo "## $e"; SLOW=1200 go $e l14b.mjs "" 200 430; done;;
 sideways) go webkit l16.mjs "" 200 1500;;
 facts) ENGINE=chromium; go webkit l1.mjs "" 200 300;;
 foot) WIDTHS=820 go webkit l15p.mjs;;
 cells) for e in webkit chromium; do for b in later $L; do ENGINE=$e; PLAYWRIGHT_BROWSERS_PATH=$([ $e = webkit ] && echo $WK || echo $CR) ENGINE=$e VIEWS=done,open WIDTHS=390,1440 SCRIPT=cells.mjs bash draw.sh $b-$e $PWD/dist-$b 90 2>&1 | grep "rror:"; done; for v in done open; do for w in 1440 390; do echo "== $e $v $w, c8567a9db36b -> $L"; python3 -I cellsdiff.py cells-later-$e-$v-$w.json cells-$L-$e-$v-$w.json | sed 's/chromium \[/before [/; s/webkit \[/now [/'; done; done; done;;
esac
# last: bash nexthead.sh last final : taps, then the rows at 390 px only
if [ "$2" = final ]; then for e in webkit chromium; do echo "## taps $e"; WIDTHS=390 go $e l20.mjs "" 200 900; done; echo "## taps, ten-letter parent"; PARENT=long WIDTHS=390 go webkit l20.mjs "-long" 200 900
for e in webkit chromium; do echo "## $e, INFRA's 577 rows"; WIDTHS=390 go $e l12.mjs; echo "## $e, ten-letter project on the parent's key"; PARENT=long MOST=120 WIDTHS=390 go $e l12.mjs -p; echo "## $e, ten letters on both keys"; KEYS=long PARENT=long MOST=120 WIDTHS=390 go $e l12.mjs -kp; done; fi
