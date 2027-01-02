#!/usr/bin/env bash
# usage: queue17.sh; the tests that the last commits of the joined head reach, once the second proof's runs are placed
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/jgc.{sum,out,log} $D/jgd.{sum,out,log}
W=$(cat $D/jg/c4)
named jgc $W 'TestClassOfAgreesWithLibpgQueryOnEachStatementTheServerSends|TestAWrongClassInTheCorpusIsAFault'; cat $D/jgc.sum
many jgd $W //:changelog_fragments_test; cat $D/jgd.sum
