set -u; cd /legion/scratch/tmp/fd
h=$(gh api repos/cybermonklabs/legion/pulls/22176 --jq .head.sha); [ "$h" = "$(cat lkc4)" ] || { echo "head is $h"; exit 1; }
gh pr edit 22176 -R cybermonklabs/legion --body-file out/lk_body3.md | tail -1
for f in ans/PRRT_*.md; do t=$(basename $f .md)
  gh api graphql -f query='mutation($t:ID!,$b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$t,body:$b}){comment{databaseId}}}' -f t=$t -F b=@$f --jq .data.addPullRequestReviewThreadReply.comment.databaseId
  gh api graphql -f query='mutation($t:ID!){resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}' -f t=$t --jq .data.resolveReviewThread.thread.isResolved; done
gh pr view 22176 -R cybermonklabs/legion --json headRefOid,mergeable,isDraft --jq '[.headRefOid,.mergeable,.isDraft]|tostring'
