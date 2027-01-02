# usage: reach.sh <new head>: which packages of the six checks' targets a diff from 38c266c9 reaches
cd /legion/workspaces/cybermonklabs/legion/infra-8535; OLD=38c266c92b72006d9c9b083ba05b583fa70df1c2
git diff --name-only $OLD $1 > /legion/scratch/tmp/t8535b/join.files; wc -l < /legion/scratch/tmp/t8535b/join.files
grep -E '^(packages/envoy|packages/contracts|tests/models|bazel|MODULE|go\.|\.bazel)' /legion/scratch/tmp/t8535b/join.files | head -80
