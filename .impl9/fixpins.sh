set -eu
cd /legion/scratch/tmp/impl9/clone; J=$(cat ../g5b.head); S=packages/envoy/internal/dispatch/api/tests/search/search_keyword_list_setting_test.go
git show $J:$S | sed 's/cd85bf4e14fa8e3bc7636a74ba8443f3700aedfc6d25f5239664fb9eebe48a0b/45340232060d8b0d5355357849eff47daecd452912bcc5be14d3befb3f311524/; s/6e20de9e820c0a9785e5e3ffb984e32e0454c08a3d8b52580dd3cd47627f379b/f1f7157348b24c5ee9dc1efc8d6f734d38b6dde422ddd50077a10a57f17733ca/' > ../pins.go
export GIT_INDEX_FILE=/legion/scratch/tmp/impl9/w2.index; rm -f $GIT_INDEX_FILE; git read-tree $J
git update-index --add --cacheinfo 100644,$(git hash-object -w ../pins.go),$S; N=$(git write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
c=$(git commit-tree $N -p $J -m "test(dispatch): the pinned texts of the keyword and the meaning pages are those of the joined code" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer"); echo $c > ../g5b2.head; echo $c; git diff --stat $J $c; git diff $J $c | grep '^[-+]' | cut -c1-180
git push origin $c:refs/heads/scratch/INFRA-10507-uw-g5b 2>&1 | tail -1
