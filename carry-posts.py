"""carry-posts.py <not read> <out dir> side=<name>: runs the release pass moved-posts-copy on a side's database with the side's own program, by the same calls in the same order as copyMovedPosts (cmd/dispatch/migrate.go): store.CopyMovedPosts, docs.DrainCopiedBlockTexts, FileMovedPosts, MarkMovedPostsCopyDone. Counts before and after, then vacuums and analyzes the tables that it wrote to, as autovacuum would."""
import os, subprocess, sys, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); n = opt['side']; tree = f'/work/tmp/own{n}/packages/envoy'; p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path=f'/z_own_{n}'))
def stop(why): print('PROVES NOTHING:', why, flush=True); sys.exit(2)
def q(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
    if g.returncode: stop('a statement failed: ' + g.stderr[:400])
    return g.stdout.strip()
if not os.path.exists(tree + '/go.mod'): stop('no tree of ' + n)
if q("select to_regclass('public.moved_posts_copy') is null") == 't': stop('this database has no record of the copy: its migration has not run')
STATE = """select 'messages ' || (select count(*) from public.messages) || ', comments ' || (select count(*) from public.comments) || ', messages that have their comment ' || (select count(*) from public.messages m join public.comments c on c.id = m.id) ||
 ', step ' || quote_literal(step) || ', done ' || done from public.moved_posts_copy"""
KINDS = "select string_agg(kind || ' ' || n, ', ' order by kind) from (select kind, count(*) as n from public.search_text_versions group by kind) x"
print('BEFORE:', q(STATE), flush=True); print('VERSIONS OF TEXTS BEFORE:', q(KINDS), flush=True)
os.makedirs(tree + '/cmd/z-tester-carry', exist_ok=True)
open(tree + '/cmd/z-tester-carry/main.go', 'w').write('''package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func main() {
	ctx := context.Background()
	stop := func(step string, err error) {
		if err != nil {
			fmt.Println("CARRY failed to", step+":", err)
			os.Exit(1)
		}
	}
	database, err := store.Open(ctx, os.Getenv("DSN_MADE"))
	stop("open the database", err)
	defer database.Pool.Close()
	stop("install the block schema", schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool))
	done, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{})
	stop("copy the posts", err)
	if done {
		fmt.Println("CARRY: the copy was done before")
		return
	}
	fmt.Println("CARRY: every step of the copy has ended")
	drained, err := docs.DrainCopiedBlockTexts(ctx, database.Pool)
	stop("drain the block texts", err)
	fmt.Println("CARRY: block texts drained", drained)
	filed, err := database.FileMovedPosts(ctx)
	stop("file the posts", err)
	fmt.Println("CARRY: posts filed", filed)
	stop("mark the copy done", store.MarkMovedPostsCopyDone(ctx, database.Pool))
	fmt.Println("CARRY: marked done")
}
''')
t = time.time(); exe = f'/work/tmp/bins/carry-{n}'; g = subprocess.run(['go', 'build', '-o', exe, './cmd/z-tester-carry'], cwd=tree, capture_output=True, text=True)
if g.returncode: stop('the step does not build: ' + g.stderr[-900:])
print(f'BUILT in {time.time() - t:.0f} s', flush=True); t = time.time(); g = subprocess.Popen([exe], env=dict(os.environ, DSN_MADE=dsn), stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
for line in g.stdout: print(line.rstrip()[:300], flush=True)
if g.wait(): stop(f'the pass ends {g.returncode}')
print(f'THE PASS took {time.time() - t:.0f} s', flush=True); print('AFTER:', q(STATE), flush=True)
t = time.time(); wrote = q("select string_agg(format('%I.%I', schemaname, relname), ' ' order by relname) from pg_stat_user_tables where schemaname = 'public' and n_mod_since_analyze > 0") or ''
for name in wrote.split(): q(f'vacuum (analyze) {name}')
print(f'VACUUMED AND ANALYZED {len(wrote.split())} tables in {time.time() - t:.0f} s:', wrote[:1500], flush=True); print('VERSIONS OF TEXTS AFTER:', q(KINDS), flush=True)
left = q("select count(*) from public.messages m where not exists (select from public.comments c where c.id = m.id)"); print('MESSAGES WITHOUT A COMMENT:', left, flush=True)
sys.exit(0 if q('select done from public.moved_posts_copy') == 't' else 2)
