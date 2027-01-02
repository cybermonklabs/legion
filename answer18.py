import json,subprocess,sys
H='9b5f9bed51f2f0502819c52e9f765e5313ae01bf'
A={
'PRRT_kwDORFy7ds7LScdK':"Done in `9b5f9bed51`: `main`'s two lists stand as they are, with `text/smalltextcases` after `text/fencecases` in both.",
'PRRT_kwDORFy7ds7LScdM':"You are right. In `9b5f9bed51` the reasons name what the reader misses: \"opens no block at a directive without attributes\" and \"opens no block at a directive with a label\".",
'PRRT_kwDORFy7ds7LScdN':"Done in `9b5f9bed51`: the reason now says both: the reader \"takes each line under a table for a row, and knows no tables where it looks for links\".",
'PRRT_kwDORFy7ds7LScdP':"Settled in `9b5f9bed51`. The editor's test now compares `answers`. `refused` and the blocks of a refused text are Go's alone, and the comment of `Case` and the pull request say so. The refusals themselves come with the task `reading-editor` (`reading-refusals`). The refused texts of this table become cases there.",
'PRRT_kwDORFy7ds7LScdR':"Done in `9b5f9bed51`. The two differences stand in the test under the constant `UNDER_A_DIRECTIVE_THAT_ONLY_THE_EDITOR_OPENS`, which gives the reason. Your five forms are rows of the table now, each with Go's answer and its reason. The architect decided that the editor's answer holds for all of them after the switch (dispatch://INFRA-8402/comment/952c5713-35e5-443c-b861-8e37f29a89ee), so the rows record both answers as they are today.",
'PRRT_kwDORFy7ds7LScdU':"Done in `9b5f9bed51`. In that row the link is now `[x][w]`, which stands once in the text, so its words fix its place. A new row has characters of two and of four bytes before a key and a link: `é😀 \u0060CORE-1\u0060 and [é](/u) CORE-2`.",
'PRRT_kwDORFy7ds7LScdW':"Done in `9b5f9bed51`: each error of `Check` that is no `DecisionBlock` fails the test.",
'PRRT_kwDORFy7ds7LScdX':"Done in `9b5f9bed51`: the line is gone and `# keep` stays.",
}
def gql(q,**v):
    a=['gh','api','graphql','-f','query='+q]
    for k,x in v.items(): a+=['-f',f'{k}={x}']
    r=subprocess.run(a,capture_output=True,text=True,cwd='/legion/repos/github.com/cybermonklabs/legion'); 
    if r.returncode: print(r.stderr[:300],r.stdout[:300])
    return r
for t,b in A.items():
    gql('mutation($t:ID!,$b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$t,body:$b}){comment{id}}}',t=t,b=b)
    r=gql('mutation($t:ID!){resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}',t=t); print(t,r.stdout.strip()[-40:])
