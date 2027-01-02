set -u -o pipefail
all=0; export RT_SECOND_ROOT=${RT_SECOND_ROOT:-/work/second}; DSN=${DISPATCH_TEST_DATABASE_URL:?no test database}
R=$PWD; echo "== revert $(git rev-parse HEAD), change $(git -C $RT_SECOND_ROOT rev-parse HEAD)"
cat > /tmp/main.go <<'GO'
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func check(what string, err error) {
	if err != nil {
		fmt.Printf("%s: %v\n", what, err)
		os.Exit(1)
	}
}

func main() {
	ctx := context.Background()
	if os.Args[1] == "files" {
		base, err := pgmigrate.Load(os.DirFS(os.Args[2]), "migrations")
		check("load the base", err)
		head, err := pgmigrate.Load(os.DirFS(os.Args[3]), "migrations")
		check("load the head", err)
		result := pgmigrate.CheckEdits("dispatch", base, head)
		result.Write(os.Stdout)
		if len(result.Refusals) > 0 {
			os.Exit(1)
		}
		return
	}
	s, err := store.Open(ctx, os.Args[2])
	check("open", err)
	defer s.Pool.Close()
	check("migrate", s.Migrate(ctx))
	var ran, rule, triggers int
	check("read", s.Pool.QueryRow(ctx, `select (select count(*) from schema_migrations where version between 20270101045900 and 20270101050009 and version <> 20270101050000),
		(select count(*) from information_schema.columns where table_name = 'refs_forms_owed' and column_name = 'rule'),
		(select count(*) from pg_trigger where tgname in ('comments_block_grammar_owed', 'refs_forms_owed_store_relay', 'block_refs_decisions_forms_owed_insert'))`).Scan(&ran, &rule, &triggers))
	fmt.Printf("migrations of the change recorded: %d, column rule: %d, old triggers and relays: %d of 3\n", ran, rule, triggers)
}
GO
build() { mkdir -p $1/packages/envoy/internal/dispatch/store/cmd/revertcheck && cp /tmp/main.go $1/packages/envoy/internal/dispatch/store/cmd/revertcheck/ && (cd $1/packages/envoy && go build -o $2 ./internal/dispatch/store/cmd/revertcheck) || { echo "== build of $2 failed"; exit 1; }; }
build $R /tmp/reverted; build $RT_SECOND_ROOT /tmp/changed
S=packages/envoy/internal/dispatch/store
step() { local want=$1 n=$2; shift 2; echo "== $n"; "$@" 2>&1 | grep -vE '^(time=|\{)' | tail -25; local e=${PIPESTATUS[0]}; if { [ $e = 0 ] && [ $want = ok ]; } || { [ $e != 0 ] && [ $want = refused ]; }; then echo "== $n: as wanted ($want)"; else echo "== $n: NOT as wanted ($want), exit $e"; all=1; fi; }
db() { psql "$DSN" -qtAc "create database $1" || exit 1; echo "$DSN" | python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.stdin.read().strip()); print(u.urlunsplit(p._replace(path="/'$1'")))'; }
command -v psql >/dev/null || echo "== no psql"
step ok "files: the revert against the change" /tmp/reverted files $RT_SECOND_ROOT/$S $R/$S
mkdir -p /tmp/control; cp -r $R/$S/migrations /tmp/control/; sed -i '/^-- replaces:/d' /tmp/control/migrations/20270101050003_*.up.sql
step refused "control, files: one emptied file without its replaces line" /tmp/reverted files $RT_SECOND_ROOT/$S /tmp/control
A=$(db rv_staging) || exit 1; B=$(db rv_empty) || exit 1
step ok "staging: the change migrates" /tmp/changed db "$A"
step ok "staging: the revert migrates after it" /tmp/reverted db "$A"
step ok "empty: the revert migrates alone" /tmp/reverted db "$B"
echo "== all=$all"; exit $all
