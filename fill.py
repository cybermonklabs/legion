import sys,os
d=os.environ['TMPDIR']+'/drop/'; head=sys.argv[1]; tested=sys.argv[2]
s=open(d+'body.md').read()
r={
'@@NOT@@':"Nothing has run yet beside the release that carries #21562, because it has no tag yet. The two-build tests, the pinned builds of `MODULE.bazel` and the release name in the waiver of the migrations follow when it has one. This pull request stays a draft until then. No run shows how long the two migrations wait on production's tables.",
'@@STORE@@':f"At `{tested}`, on the build cluster with plain `go test`, the 58 tests of the generated row rules pass and so do 379 tests of migrations, locks, retired indexes and table statements (run `legion-rt`, `drop-tables` on the head of #21562). One test fails there, `TestAWriteWhoseCancelIsLostHoldsNoLockOnceItsConnectionCloses`. It touches none of these tables and fails in the same way with plain `go test` at `817d9cc4b582`, an earlier head of #21562.",
'@@TWO@@':"Not run yet at this head. `dispatch_twobuild_previous_test` and `dispatch_twobuild_previous_documents_test` need the release that carries #21562 as the older build: an older one fails without the tables, as it must.",
'@@PAGE@@':"`//packages/dispatch:e2e_cross_build_previous` passes at `4adec67d0a1e`, this change on `main` at `399f783af661` joined with #21562 (run `20270102T081144Z-4adec67d0a1e-0659`). A page of the older build stays open on the Legion view of an issue while this build takes over, and it shows the next change of the issue without a reload. Then the builds change places. It runs again at the final head.",
'@@TESTS@@':f"At `{tested}`, `go build ./...` passes, and so does `go vet` of all of Dispatch with no tag and with the tags `testhooks`, `twobuild` and `testhooks multiprocess`. At `4adec67d0a1e`, the type checks of `packages/contracts` and `packages/dispatch` pass, and so do the 9 tests of `live.test.ts` and the 252 tests of the four web test files that this change edits (run `20270102T081141Z-4adec67d0a1e-5b7e`). In the same tree, the Go tests of `store`, `storetest`, `delivery`, `mergebotstore`, `refs` and the other packages that this change touches ran with plain `go test`: 4,559 pass and 3 fail (run `20270102T081141Z-4adec67d0a1e-b256`). The three are the cancel test named above, `TestTheCIIntakeWritesALineForEachAnswerToItsDurable`, which needs DuckDB, and `TestAProcessCountsCatalogueDeferredFunctionsAndKeepsBothFactsInEvidence`, which needs PostgreSQL 18.7. That run had neither.",
'@@HEAD@@':head}
for k,v in r.items():
    assert s.count(k)>=1,k; s=s.replace(k,v)
s=s.replace(" (run `legion-rt`, `drop-tables` on the head of #21562)",f" (run `{sys.argv[3]}`)")
assert '@@' not in s; open(d+'body-now.md','w').write(s)
