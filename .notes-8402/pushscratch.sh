id=$1 branch=$2; R=/legion/workspaces/cybermonklabs/legion/infra-8402
for i in 1 2 3 4 5 6 7 8; do git -C $R -c pack.threads=1 -c pack.windowMemory=8m -c core.packedGitLimit=32m push -q -f origin "$id:refs/heads/infra-8402/$branch" && echo "pushed $branch $id" && exit; sleep 6; done; echo "NOT pushed $branch"
