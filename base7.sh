# base7.sh <label> <dist>: WebKit at 820 px by touch and 1440 px with a mouse: heights and titles, press area, and the foot of the lists at three widths
cd $TMPDIR/t2/prod; L=$1 D=$2; wk() { ENGINE=webkit PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/tmp/pw SCRIPT=$1 bash draw.sh $L $D ${2:-250} 2>&1 | grep -v '^dispatch proxy\|pid=\|^exit 0' | cut -c1-1100; }
echo "## foot"; TOUCH=1 LISTS=done,open,priorities${PRIORITY:+,priority} SIZES=820x1180,390x844 wk height.mjs 200; LISTS=done,open,priorities SIZES=1440x900 wk height.mjs 120
echo "## heights and titles at 820"; TOUCH=1 WIDTHS=820 wk l12.mjs 280
echo "## press area"; TOUCH=1 WIDTHS=820 LIMIT=100 wk l24.mjs 280; TOUCH=1 WIDTHS=820 wk edges.mjs 200; TOUCH=0 WIDTHS=1440 LIMIT=100 wk l24.mjs 280; TOUCH=0 WIDTHS=1440 wk edges.mjs 200; date -u +%T
