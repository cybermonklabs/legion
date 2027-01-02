s=0; T=TestBlockedIssuesAreNotStartedAgainstScratchDispatch
run() { go -C packages/daemon test ./internal/daemon -count=$1 -timeout 25m -run "^$T\$" -v 2>&1 | grep -aE "^(ok|FAIL|panic)|^--- (FAIL|PASS)|testbuild" | cut -c1-200; }
echo "== head"; run 3
git fetch -q origin 0ee247d02530ed1451bf01505536115a34993cb5 && git checkout -q 0ee247d02530ed1451bf01505536115a34993cb5
echo "== base: the head of #22664, without the callers"; run 3
git checkout -q 1312523ae3d9d65067d886e5116c4f92905d9d96
echo "== head with the other tests of its shard's size beside it"; run 2
exit $s
