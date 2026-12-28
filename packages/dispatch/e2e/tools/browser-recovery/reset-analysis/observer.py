from pathlib import Path
import sys, shutil
stage=Path(__file__).parent
b=Path('packages/dispatch/e2e');go=Path('packages/envoy/internal/dispatch');db=go/'store'
def swap(path,old,new):
 s=path.read_text();assert s.count(old)==1,(str(path),old,s.count(old));path.write_text(s.replace(old,new))
mode=sys.argv[1]
if mode=='control':
 swap(b/'run-server.sh','export B0_REPLACE_POOL=0','export B0_REPLACE_POOL=1')
 sys.exit()
if mode=='restore':
 swap(b/'run-server.sh','export B0_REPLACE_POOL=1','export B0_REPLACE_POOL=0')
 sys.exit()
if mode=='lazy':
 swap(b/'global-setup.ts','  finishBlockSeeding = await seedRunBlockStates(stacks, process.argv, config.rootDir);','  finishBlockSeeding = undefined;')
 sys.exit()
assert mode in ('base','head')
shutil.copyfile(stage/'first-page-evidence.ts',b/'first-page-evidence.ts')
swap(b/'test.ts','import { test as base } from "@playwright/test";', 'import { evidenceTest as base } from "./first-page-evidence";')
if mode=='head':
 swap(b/'foot-sweep.e2e.ts','{ annotation: NO_SERVER_STATE },','{ annotation: [NO_SERVER_STATE, {type: "dispatch-no-first-page"}] },')
else:
 swap(b/'foot-sweep.e2e.ts','hides its centre @foot", async ({','hides its centre @foot", { annotation: { type: "dispatch-no-first-page" } }, async ({')
swap(b/'harness-postgres.ts','const settings = [','''const settings = [
  "log_connections=on",
  "log_disconnections=on",
  "log_line_prefix=B0@%n@%p@%c@%a@%d@",
''')
swap(b/'harness-postgres.ts','const log = join(dir, "postgres.log");','const log = join(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? dir, "b0-previous-postgres.log");')
swap(b/'psql.ts','  env.PGAPPNAME = applicationName;', '''  env.PGAPPNAME = applicationName;
  env.PGOPTIONS = "-c log_duration=on";''')
swap(b/'run-server.sh','database_url="$DATABASE_URL"','''database_url="$DATABASE_URL"
b0_server=${DISPATCH_E2E_PROCESS_NAME:-a}
export B0_REPLACE_POOL=0''')
swap(b/'run-server.sh','export DATABASE_URL="$database_url" DISPATCH_APP_PEM_B64=', '''export PGAPPNAME="obs-$b0_server"
export DATABASE_URL="$database_url" DISPATCH_APP_PEM_B64=''')
swap(db/'store.go','config.MaxConns = sizes.Shared','''config.MaxConns = sizes.Shared
    config.ConnConfig.RuntimeParams["application_name"] = "request-" + config.ConnConfig.RuntimeParams["application_name"]''')
swap(db/'pool.go','config := p.pool.Config().Copy()\n\tconfig.MaxConns = size','''config := p.pool.Config().Copy()
    if applicationName == "" { applicationName = "obs-aux" }
    config.MaxConns = size''')
swap(db/'request_time.go','func (requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {','''func (requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
    if data.Conn != nil && timedSpanOf(ctx) != nil { println("B0_acquire", time.Now().UnixMicro(), data.Conn.PgConn().PID(), timedSpanOf(ctx).timing) }''')
if mode=='head':
 swap(db/'pool.go','func (p *Pool) Close() {','''func (p *Pool) ReplaceForB0Control() { p.pool.Reset() }
func (p *Pool) Close() {''')
 hook=go/'api/database_test_hooks.go'
 swap(hook,'"container/list"','"container/list"\n    "os"')
 swap(hook,'s.runTestHookEverywhere(w, r, testHookCall{Hook: hookForgetDatabase})','''if os.Getenv("B0_REPLACE_POOL") == "1" {
        println("B0_replace")
        s.deps.Store.Pool.ReplaceForB0Control()
    }
    s.runTestHookEverywhere(w, r, testHookCall{Hook: hookForgetDatabase})''')
 # An independent statement on the same session observes that the restore has committed.
 swap(b/'reset.ts','''    })
  );
}

export function stackBlockStates''','''    }),
    "DO $$ BEGIN RAISE LOG 'B0_commit_seen'; END $$"
  );
}

export function stackBlockStates''')
# Record multiple distinct real HTTP transactions on both builds using an observer in the disposable database, including the unmodified previous executable.
swap(b/'cross-build.multiprocess.e2e.ts','    const on = { process: server };\n    await createProject({ key: "XB", name: "Cross build" }, on);','''    const on = { process: server };
    await sql(`CREATE OR REPLACE FUNCTION public.b0_observe() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN RAISE LOG 'B0_write % %', TG_TABLE_NAME, txid_current(); RETURN NULL; END $$`,
      ...["issues", "comments", "projects", "asks"].map(table => `CREATE OR REPLACE TRIGGER b0_observe AFTER INSERT ON public.${table} FOR EACH ROW EXECUTE FUNCTION public.b0_observe()`));
    await createProject({ key: "XB", name: "Cross build" }, on);''')
