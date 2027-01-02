set -eu; cd /legion/scratch/tmp/fd; unset GIT_DIR GIT_INDEX_FILE; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m; G=/legion/repos/github.com/cybermonklabs/legion/.git
sed -i 's/unless it drops a table that points there: Postgres/unless it drops a table that points to that one: Postgres/' lk/README.md lf/README.md
A=$(cat lkc4); rm -f lkc5 lfc2; bash bin/mk.sh $A lk5.tsv lk5.msg $A > lkc5.new; mv lkc5.new lkc5; bash bin/mk.sh $(cat lkc5) lf/edits.tsv lf/msg $(cat lkc5) > lfc2.new; mv lfc2.new lfc2
echo "lkc5 $(cat lkc5) lfc2 $(cat lfc2)"; git --git-dir=$G diff $A $(cat lkc5) | grep -E '^[-+]' | cut -c1-260; git --git-dir=$G diff --stat $(cat lkc5) $(cat lfc2) | tail -7
