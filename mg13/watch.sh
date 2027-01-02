# mg13/watch.sh: once a minute, is the final ref of g0102-5b there? then the carry
cd /legion/scratch/tmp/sc
for i in $(seq 120); do git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git ls-remote origin refs/train/check/g0102-5b 2>/dev/null | grep -q . && { date -u +'there at %H:%M'; exec bash mg13/carry2.sh refs/train/check/g0102-5b; }; sleep 60; done; echo "not there after two hours"
