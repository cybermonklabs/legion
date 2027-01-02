# join.sh <label> <dist>: row heights, the title's first line and the press area, WebKit only
cd $TMPDIR/t2/prod; L=$1 D=$2; go() { ENGINE=webkit PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/tmp/pw SCRIPT=$1 bash draw.sh $L-wk $D ${2:-250} 2>&1 | grep -v '^dispatch proxy\|pid=\|^exit 0' | cut -c1-900; }
echo "## heights, every row with a count"; WIDTHS=390,1440 go l12.mjs 280
echo "## first line, hard rows"; go tops.mjs 150
echo "## press area"; TOUCH=1 WIDTHS=390 go l24.mjs 280; TOUCH=1 WIDTHS=390 go edges.mjs 200
