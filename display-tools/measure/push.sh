# one commit on the measuring branch with display.go, engine-display.ts and their two hooks
set -eu
here=$TMPDIR/disp/measure
cd $TMPDIR/disp/edit
base=$(git -C /legion/repos/github.com/cybermonklabs/legion rev-parse origin/infra-10564/measure)
export GIT_INDEX_FILE=$here/index
own=$(cat $TMPDIR/disp/try.commit)
merged=$(git merge-tree --write-tree --name-only $own $base | tee $here/merged.txt | head -1) || true
git read-tree $merged
sed -n '2,/^$/p' $here/merged.txt | grep . | while read -r path; do git update-index --cacheinfo $(git ls-tree $own -- "$path" | awk '{print $1","$3}'),"$path"; done
E=packages/envoy/internal/dispatch/enginespeed; T=packages/proof-editor/src
git show $base:$E/main.go > $here/main.go
python3 -I - $here <<'PY'
import sys
h=sys.argv[1]
def sub(f, pairs):
    s=open(h+"/"+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,a,s.count(a)); s=s.replace(a,b)
    open(h+"/"+f,"w").write(s)
sub("main.go",[
('	flag.Parse()\n','''	turns := flag.Int("turns", 2, "how many calls for display run at once")
	wait := flag.Duration("wait", 150*time.Millisecond, "how long one answer waits for its turns")
	rounds := flag.Int("rounds", 200, "how often the readers and searches of the mode display ask at once")
	shares := flag.String("shares", "75,5,20", "the shares of comment pages, old versions and issue trees among the readers")
	readRate := flag.Float64("reads", 0, "readers that arrive each second")
	searchRate := flag.Float64("searches", 0, "searches that arrive each second")
	writeRate := flag.Float64("writes", 25, "edits and uploads that arrive each second")
	duration := flag.Duration("for", 5*time.Minute, "how long the readers arrive")
	callSize := flag.Int("call", 64, "the most KB of Markdown in one call for display")
	begunFirst := flag.Bool("begun-first", false, "an answer that had a turn goes before those that had none")
	quiet := flag.Duration("quiet", time.Minute, "how long the edits run without readers")
	flag.Parse()
'''),
('	case "blocks":\n','''	case "display":
		warmUp(engine, *instances, *warmth)
		measureDisplay(engine, displayPlan{
			instances: *instances, turns: *turns, rounds: *rounds, wait: *wait, duration: *duration, readers: 20, searches: 5,
			shares: sharesOf(*shares), readRate: *readRate, searchRate: *searchRate, writeRate: *writeRate,
			callBytes: *callSize << 10, begunFirst: *begunFirst, quiet: *quiet,
		})
	case "blocks":
'''),
])
PY
add() { git update-index --add --cacheinfo 100644,$(git hash-object -w $here/$1),$2; }
add main.go $E/main.go; add display.go $E/display.go
commit=$(git commit-tree $(git write-tree) -p $own -p $base -m "test(dispatch): time reading for display in V8 beside edits (INFRA-8402)" -m "Omp-Session: 01a2d507-4b08-7e65-84d1-bb788f897544
Legion-Role: implementer")
git push -q -f origin $commit:refs/heads/legion/INFRA-8402.display-measure
echo $commit
