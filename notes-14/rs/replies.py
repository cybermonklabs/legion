import json,os,subprocess,sys
head=sys.argv[1]; short=head[:10]
R={
5121161175:f"Fixed in {short}. `ReadPiece` now takes only the labels that the piece names, and leaves out those that it defines. For a `Sent` text that is `referredLabels`, as today. For a `Stored` text it is `KeyFootnoteLabels(…).Written`, since `referredLabels` misses a label with an escape in it (`[^h\\]i]`), which the corpus has. For writing, `standInDefinitions` adds none where the blocks hold no `^`. It does not pick by label there: a comparison of labels with the blocks' text would miss one such as `` `x` ``. New test: `TestAPieceKeepsItsReferencesToFootnotesOutsideIt`, with your size case.",
5121161179:f"Fixed in {short}. A `Stored` piece takes the second reading once `cutStandIns` cut the definitions off, with no comparison. `Sent` keeps `sameButReferences`. The case is a row of `TestAPieceKeepsItsReferencesToFootnotesOutsideIt`.",
5121161182:f"Fixed in {short}. `readRefused` walks the whole tree. The case is a row of `TestARefusedStoredPieceKeepsWhatCanBeRead`.",
5121161185:f"Fixed in {short}. Each block that is taken out of a refused container has its own start. `checkStoredReading` now also asks that the starts of each corpus document go up. That found one more fault: a table right behind a line of text had the start of that text. `Starts` now holds the table's own. Rows for both are in the tests.",
5121161188:f"Fixed in {short}. The addresses of the links in a refused stored text are added up before anything is converted. Past `MaxDocumentBytes`, only the lists with their checkboxes stay, without text. Two rows of `TestARefusedStoredPieceKeepsWhatCanBeRead` show both sides of the limit.",
5121161191:f"Fixed in {short}. The offset is there, and the comment on `Writing` says that this run has an empty Markdown. New test: `TestARunOfAnEmptyParagraphHasNoText`.",
5121161197:f"Fixed in {short}. `Run.Check` refuses it with `ErrRequest`, and `TestAPieceWithoutSourceOrPlaceIsRefused` has the row.",
5121161204:f"Fixed in {short} with `writtenClass`. The comment on `Run.Before` names the empty paragraphs. Your case is in `TestARunOfAnEmptyParagraphHasNoText`.",
5121161208:f"Fixed in {short}. `config check`, `migrate` and the server now refuse by one function, `editorCodeRefusal`. The guide and this pull request's body say so.",
5121161213:f"Done in {short}. `docs.API` has `Codec()`, `NewDocumentsDeps` uses it, and `DocumentsDepsInput.Text` and the fallback are gone.",
5121161217:f"Fixed in {short}: the two rows that you name stand there now.",
5121161221:f"Fixed in {short}. The comment names `RefuseUncreatable` for a piece that goes into a document. The check of a whole upload comes with the pull request that moves uploads.",
5121161224:f"Fixed in {short}. `Respelled` leaves a paragraph with inline HTML alone, and its test holds your example.",
}
q='''query{repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:22611){reviewThreads(first:100){nodes{id isResolved comments(first:1){nodes{databaseId}}}}}}}'''
threads=json.loads(subprocess.run(['legion','gh','api','graphql','-f','query='+q],capture_output=True,text=True,check=True).stdout)
ids={t['comments']['nodes'][0]['databaseId']:t['id'] for t in threads['data']['repository']['pullRequest']['reviewThreads']['nodes']}
for c,body in R.items():
    m='mutation($t:ID!,$b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$t,body:$b}){comment{url}} resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}'
    r=subprocess.run(['legion','gh','api','graphql','-f','query='+m,'-f','t='+ids[c],'-f','b='+body],capture_output=True,text=True)
    print(c,r.returncode,(r.stdout+r.stderr)[:200])
