G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"; C=$(cat $TMPDIR/ow/join43.commit)
$G push -q origin $C:refs/heads/INFRA-10508/scratch-repairs 2>&1 | tail -2
cd $TMPDIR/ow/videos-ws
jj git fetch --remote origin --branch 'exact:INFRA-10508/scratch-repairs' 2>&1 | tail -1
jj new $C 2>&1 | tail -1
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -2
(cd packages/contracts && bun run gen:go 2>&1 | tail -1; bun run gen:api 2>&1 | tail -1)
(cd packages/dispatch && bun run contributions 2>&1 | tail -1)
echo "== changed by the generators"; jj diff --stat | cat | cut -c1-200
echo "== old words the join left"; grep -rnE "ask this question again|open this ask again|unless the session restarted|session answered with an error|taken as the session's|from the session's queue|that session is stopped|reached that session|Sending to this session|Waiting on me\b|refresh the questions|Project documents\b|terminal session at" packages docs scripts skills --include=*.ts --include=*.tsx --include=*.go --include=*.json --include=*.md --include=*.sh -l --exclude-dir=node_modules --exclude-dir=dist | sort
