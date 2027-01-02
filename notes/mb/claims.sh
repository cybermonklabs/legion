G=/legion/repos/github.com/cybermonklabs/legion/.git; C=$(cat /legion/scratch/tmp/fd/mb/r1); S=packages/envoy/internal/dispatch/store
g() { echo "== $1"; timeout 20 git --git-dir=$G grep -n -F "$1" $C -- "${@:2}" | cut -d: -f2- | cut -c1-170 | sed -n 1,4p; }
g 'func (s *Store) endStepsOfLeavingTables' $S; g 'func TestTheKeyFillEndsWhereverTheStepsOfItStand' $S; g keysBeforeRowSecurity $S; g 'var droppedTables' $S; g 'rollback floor is' docs/site/src/content/docs/dispatch/server; g 'v102.3.0' .github docs/site/src/content/docs/dispatch/server packages/envoy/cmd
