import json,subprocess,sys
head=sys.argv[1]; s=head[:12]
R={
"PRRT_kwDORFy7ds7LJd-m":f"""Fixed in {s}. Each stored answer now moves `validated_at` on: the start of the read, or one microsecond past the stored time where that is later. So A's agreeing answer in your order changes the time, C notices it, and C's "public" ends the repository's evidence instead of opening the file.

I kept the time from going back, rather than `validated_at = excluded.validated_at`, so that two stores can never leave the same time.

Both of your orders are store rows of `TestOverlappingReadsThatDisagreeMakeEveryReaderAskGitHubAgain`, and the first also runs through the route: `TestAPublicAnswerStoredAfterTwoPrivateReadsOpensNeitherFile`.""",
"PRRT_kwDORFy7ds7LJd-r":f"""Fixed in {s}, with the repair that you proposed. An answer that contradicts one stored while its read ran now ends the repository's evidence in the same transaction. Every process then asks GitHub again, also when the second request fails or the process stops. `unstored` is gone from both loops.

The answer itself is stored too, as evidence that has ended. Without that, a third read which overlaps both did not see that it differs.

The tests whose second request fails are the two "GitHub fails afterwards" rows of `TestAReadThatLearnsItsRepositoryIsPrivateSendsNobodyWithoutAccessItsLines`, one for the read and one for the recheck.""",
"PRRT_kwDORFy7ds7LJd-u":f"""Fixed in {s}. `Publish` now answers `false` only for a lost claim, where the other read's file is the right answer. After a contradiction the file is stored, the evidence ends, and the reader's last check asks GitHub again. It no longer gives up after two checks that other reads ended, and goes on until the 30 seconds of the read are over.

Your order is `TestAReadOfAReopenedRepositorySendsItsLinesThoughAnEarlierReadOfTheSameFileStoredPrivate`. The repeated check has a test of its own: `TestAReadSendsItsLinesThoughItsEvidenceEndsAtEveryRequestToGitHub`.""",
"PRRT_kwDORFy7ds7LJd-2":f"""Fixed in {s}. The test calls the hook on process A alone, and `read_claim` is no longer in the type that goes through the proxy. `//packages/dispatch:e2e_verified_github_events_1` to `_6` pass on this head's tree.""",
"PRRT_kwDORFy7ds7LJd-7":f"""Fixed in {s}: `TestTwoOverlappingReadsThatBothFindTheRepositoryPublicStoreBothFiles` has one row for each order.""",
"PRRT_kwDORFy7ds7LJd--":f"""Fixed in {s}: one table, `TestOverlappingReadsThatDisagreeMakeEveryReaderAskGitHubAgain`, replaces both, and no order stands in it twice.""",
"PRRT_kwDORFy7ds7LJd_B":f"""Fixed in {s}: the sentences in `ARCHITECTURE.md` and the comment of `Publish` are rewritten for the new rule. They now say that an answer overtaken by another answer or by an event is stored as evidence that has ended.""",
}
q="mutation($t:ID!,$b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$t,body:$b}){comment{url}} resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}"
for t,b in R.items():
    if len(sys.argv)>2 and sys.argv[2]=="post":
        r=subprocess.run(["gh","api","graphql","-f",f"query={q}","-f",f"t={t}","-f",f"b={b}"],capture_output=True,text=True)
        print(t,r.returncode,(r.stdout or r.stderr)[:220])
    else: print(t,len(b))
