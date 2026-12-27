package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

var guardCorpus = flag.String("guard-corpus", "", "absolute path of a migrations directory for the syntax guards to read, with no database")

func TestMigrationSyntaxGuards(t *testing.T) {
	for _, test := range []struct {
		name  string
		sql   string
		guard int
	}{
		{"ordinary SQL", `create table t (id integer); insert into t values (1); update t set id = 2;`, 0},
		{"initial set", `set lock_timeout = '500ms'; alter table t add column x integer;`, 0},
		{"initial local set", `-- explanatory header\nset local lock_timeout = '500ms'; select 1;`, 0},
		{"initial statement timeout", `set statement_timeout = '1s'; select 1;`, 0},
		{"initial local statement timeout", `-- explanatory header\nset local statement_timeout = '1s'; select 1;`, 0},
		{"leading lock then statement timeout", `set local lock_timeout = '400ms'; set local statement_timeout = '1s'; alter table t add column x integer;`, 0},
		{"leading statement then lock timeout", `set statement_timeout = '1s'; set lock_timeout = '400ms'; alter table t add column x integer;`, 0},
		{"leading mixed timeout scope", `set local statement_timeout = '1s'; set session lock_timeout = '400ms'; select 1;`, 0},
		{"leading timeout names ignore case", `set "STATEMENT_TIMEOUT" = '1s'; set "LOCK_TIMEOUT" = '400ms'; select 1;`, 0},
		{"leading timeout pair with comments", `-- header\nset lock_timeout = '400ms'; /* limits */ ; set local statement_timeout = '1s'; select 1;`, 0},
		{"scoped routine timeout from current", `create function f() returns integer language sql set statement_timeout from current as $$select 1$$;`, 0},
		{"timeout values are not evaluated by guards", `set lock_timeout = 0; set statement_timeout = '120s'; select 1;`, 0},
		{"role statement timeout affects later sessions", `alter role current_user set statement_timeout = '30s';`, 0},
		{"database statement timeout affects later sessions", `alter database test set statement_timeout = '30s';`, 0},
		{"system statement timeout affects later sessions", `alter system set statement_timeout = '30s';`, 0},
		{"role statement timeout reset affects later sessions", `alter role current_user reset statement_timeout;`, 0},
		{"database statement timeout reset affects later sessions", `alter database test reset statement_timeout;`, 0},
		{"system statement timeout reset affects later sessions", `alter system reset statement_timeout;`, 0},
		{"later-session settings do not repeat request timeout", `set lock_timeout = '400ms'; set statement_timeout = '1s'; alter role current_user set statement_timeout = '30s'; alter role current_user in database test set statement_timeout = '60s'; alter database test set statement_timeout = default; alter system set statement_timeout = '90s';`, 0},
		{"scoped routine statement timeout", `create function f() returns integer language plpgsql set statement_timeout = '30s' as $$begin return 1; end$$;`, 0},
		{"scoped routine both timeouts", `create function f() returns integer language sql set lock_timeout = '5s' set statement_timeout = '30s' as $$select 1$$;`, 0},
		{"scoped atomic routine both timeouts", `create function f() returns integer language sql set statement_timeout = '30s' set lock_timeout = '5s' begin atomic return 1; end;`, 0},
		{"scoped statement timeout does not admit a strong body", `create function f() returns void language plpgsql set statement_timeout = '30s' as $$begin lock table t; end$$;`, 1},
		{"dynamic literal role statement timeout", `do $$begin execute 'alter role current_user set statement_timeout = ''30s'''; end$$;`, 0},
		{"dynamic literal role statement timeout reset", `do $$begin execute 'alter role current_user reset statement_timeout'; end$$;`, 0},
		{"dynamic formatted role statement timeout default", `do $$begin execute format('alter role %I set statement_timeout = default', current_user); end$$;`, 0},
		{"dynamic formatted role statement timeout reset", `do $$begin execute format('alter role %I reset %I', current_user, 'statement_timeout'); end$$;`, 0},
		{"dynamic role setting follows request timeouts", `set local statement_timeout = '1s'; set local lock_timeout = '400ms'; do $$begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end$$;`, 0},
		{"comments and literals", `select 'truncate t; savepoint x; set lock_timeout = 0', $$set_config('lock_timeout','0',true)$$; /* call p(); */ -- lock table t;`, 0},
		{"quoted identifiers", `select "set_config", "lock_timeout" from "truncate";`, 0},
		{"ordinary function", `create function f() returns integer language plpgsql as $$begin insert into t values (1); perform g(); return 1; end$$;`, 0},
		{"function quoted text", `create function f() returns text language plpgsql as $$begin return 'truncate t; set lock_timeout = 0'; end$$;`, 0},
		{"SQL quoted text", `create function f() returns text language sql as $$select 'lock table t; truncate t'$$;`, 0},
		{"SQL atomic body", `create function f() returns integer language sql begin atomic select 1; return 2; end; select 3;`, 0},
		{"SQL return body", `create function f() returns integer return 1;`, 0},
		{"SQL VALUES body", `create function f() returns integer language sql as $$values (1)$$;`, 0},
		{"MERGE body", `create function f() returns void language plpgsql as $$begin merge into t using s on t.id = s.id when matched then update set id = s.id when not matched then insert values (s.id); delete from s; end$$;`, 0},
		{"DML branch DO", `do $$begin if false then insert into t values (1); end if; end$$;`, 0},
		{"DML loop DO", `do $$begin for i in 1..2 loop perform f(); end loop; end$$;`, 0},
		{"DML exception DO", `do $$begin insert into t values (1); exception when others then raise; end$$;`, 0},
		{"straight line DDL DO", `do $$begin alter table t add column x integer; end$$;`, 0},
		{"dynamic ALTER TABLE with a declared integer", `do $$\ndeclare h integer;\nbegin\n  select coalesce(max(version), 0) + 1 into h from public.text_trees;\n  execute format('alter table public.text_trees add constraint text_trees_legacy_versions check (version < %s) not valid', h);\nend $$;`, 0},
		{"dynamic ALTER ROLE with quoted values", `do $$\nbegin\n	execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s');\nend\n$$;`, 0},
		{"dynamic ALTER ROLE with a literal setting name", `do $$begin execute format('alter role %I set %I = %L', current_user, 'statement_timeout', '30s'); end$$;`, 0},
		{"dynamic ALTER TABLE literal", `do $$begin execute 'alter table t add column x integer'; end$$;`, 0},
		{"dynamic ALTER TABLE with declared bigints in a name", `do $$declare low BIGINT := 1; high bigint := 2; begin execute format('alter table t attach partition t_v%s for values from (%s) to (%s)', low, low, high); end$$;`, 0},
		{"concurrent index", `create index concurrently if not exists i on t (id);`, 0},
		{"top-level REINDEX TABLE", `reindex table t;`, 0},
		{"top-level REINDEX INDEX", `reindex index i;`, 0},
		{"top-level CLUSTER", `cluster t using i;`, 0},
		{"top-level REFRESH", `refresh materialized view m;`, 0},
		{"top-level REFRESH CONCURRENTLY", `refresh materialized view concurrently m;`, 0},
		{"strong words in body comment", `create function f() returns void language plpgsql as $$begin /* truncate t; */ insert into t values (1); -- set local lock_timeout = 0
end$$;`, 0},
		{"unrelated set_config", `select pg_catalog.set_config('work_mem', '8MB', true);`, 0},
		{"unrelated body set_config", `create function priority_members_mark_exclusive() returns trigger language plpgsql as $$begin perform pg_catalog.set_config('dispatch.priority_members_exclusive', 'on', true); return null; end$$;`, 0},
		{"routine configurations", `create function f() returns integer language plpgsql set plan_cache_mode = force_custom_plan set work_mem = '8MB' set search_path = public as $$begin return 1; end$$;`, 0},
		{"scoped historical lock_timeout", `create function public.owner_lock_legacy_registration() returns trigger language plpgsql set lock_timeout = '5s' as $$begin perform pg_catalog.pg_advisory_xact_lock(1331121735, 0); insert into public.owner_lock_legacy_mark(singleton, seen_at) values (true, now()) on conflict (singleton) do update set seen_at = excluded.seen_at; return new; end$$;`, 0},
		{"rowtype fields", `create function f() returns integer language plpgsql as $$declare p public.t%rowtype; begin select * into p from public.t; p.id := 2; return p.id; end$$;`, 0},
		{"record default expression", `create function f() returns void language plpgsql as $$declare r record := row(1); begin return; end$$;`, 0},
		{"function DDL", `create function f() returns void language plpgsql as $$begin alter table t add column x integer; end$$;`, 1},
		{"function false branch LOCK", `create function f() returns void language plpgsql as $$begin if false then lock table t; end if; end$$;`, 1},
		{"function TRUNCATE", `create function f() returns trigger language plpgsql as $$begin truncate public.t; return null; end$$;`, 1},
		{"function CALL", `create function f() returns void language plpgsql as $$begin call p(); end$$;`, 1},
		{"function dynamic SQL", `create function f() returns void language plpgsql as $$begin execute 'select 1'; end$$;`, 1},
		{"function dynamic return", `create function f() returns setof integer language plpgsql as $$begin return query execute 'select 1'; end$$;`, 1},
		{"function dynamic cursor", `create function f() returns void language plpgsql as $$declare c refcursor; begin open c for execute 'select 1'; end$$;`, 1},
		{"function dynamic loop", `create function f() returns void language plpgsql as $$declare r record; begin for r in execute 'select 1' loop null; end loop; end$$;`, 1},
		{"scoped timeout does not admit a strong body", `create function f() returns void language plpgsql set lock_timeout = '5s' as $$begin lock table t; end$$;`, 1},
		{"uncalled function REINDEX", `create function f() returns void language plpgsql as $$begin reindex table t; end$$;`, 1},
		{"uncalled function REINDEX CONCURRENTLY", `create function f() returns void language plpgsql as $$begin reindex table concurrently t; end$$;`, 1},
		{"uncalled function CLUSTER", `create function f() returns void language plpgsql as $$begin cluster t using i; end$$;`, 1},
		{"uncalled function REFRESH", `create function f() returns void language plpgsql as $$begin refresh materialized view m; end$$;`, 1},
		{"uncalled function REFRESH CONCURRENTLY", `create function f() returns void language plpgsql as $$begin refresh materialized view concurrently m; end$$;`, 1},
		{"SQL function REFRESH", `create function f() returns void language sql as 'refresh materialized view m';`, 1},
		{"function COPY", `create function f() returns void language plpgsql as $$begin copy t from '/dev/null'; end$$;`, 1},
		{"function SET of another setting", `create function f() returns void language plpgsql as $$begin set local work_mem = '8MB'; end$$;`, 1},
		{"SQL AS DDL", `create function f() returns void language sql as 'alter table t add column x integer';`, 1},
		{"SQL atomic DDL", `create function f() returns void language sql begin atomic alter table t add column x integer; end;`, 1},
		{"SQL SELECT INTO", `create function f() returns integer language sql as $$select 1 into hidden$$;`, 1},
		{"procedure DDL", `create procedure p() language plpgsql as $$begin truncate t; end$$;`, 1},
		{"DO false branch DDL", `do $$begin if false then alter table t add column x integer; end if; end$$;`, 1},
		{"DO loop DDL", `do $$begin for i in 1..2 loop truncate t; end loop; end$$;`, 1},
		{"DO exception DDL", `do $$begin alter table t add column x integer; exception when others then raise; end$$;`, 1},
		{"DO branch outside DDL", `do $$begin if false then null; end if; truncate t; end$$;`, 1},
		{"DO case CALL", `do $$begin case when false then call p(); else null; end case; end$$;`, 1},
		{"DO branch dynamic", `do $$begin if false then execute 'alter table t add column x integer'; end if; end$$;`, 1},
		{"DO labelled exit", `do $$<<work>> begin exit work when true; alter table t add column x integer; end$$;`, 1},
		{"DO branch REINDEX", `do $$begin if false then reindex table t; end if; end$$;`, 1},
		{"DO defines hidden routine", `do $$begin create function f() returns void language sql as 'truncate t'; end$$;`, 1},
		{"set_config name split over lines", `select set_config('lock_'\n'timeout', '0', true);`, 3},
		{"known truncate trigger", `-- The one trigger that may run it.\nCREATE TRIGGER meaning_vectors_truncate AFTER TRUNCATE ON public.embeddings\nFOR EACH STATEMENT EXECUTE FUNCTION public.meaning_vectors_embedding_truncate();`, 0},
		{"truncate trigger removed", `drop trigger meaning_vectors_truncate on public.embeddings;`, 0},
		{"truncate function removed", `drop function if exists public.meaning_vectors_embedding_truncate() cascade;`, 0},
		{"truncate function in a comment", `-- public.meaning_vectors_embedding_truncate() stays as it is.\nselect 1;`, 0},
		{"longer function name", `create function public.meaning_vectors_embedding_truncate_count() returns integer language sql as 'select 1';`, 0},
		{"truncate function referenced with quoted names", `select "public"."meaning_vectors_embedding_truncate"();`, 1},
		{"truncate function in a literal", `insert into public.t values ('public.meaning_vectors_embedding_truncate()');`, 1},
		{"trigger of the truncate function's name removed", `drop trigger meaning_vectors_embedding_truncate on public.t;`, 1},
		{"truncate function attached, used and dropped", `create trigger x after insert on public.t for each row execute function public.meaning_vectors_embedding_truncate(); insert into public.t select 1 where false; drop trigger x on public.t;`, 1},
		{"known trigger on another table", `create trigger meaning_vectors_truncate after truncate on public.t for each statement execute function public.meaning_vectors_embedding_truncate();`, 1},
		{"known trigger for each row", `create trigger meaning_vectors_truncate after insert on public.embeddings for each row execute function public.meaning_vectors_embedding_truncate();`, 1},
		{"truncate function renamed", `alter function public.meaning_vectors_embedding_truncate() rename to harmless;`, 1},
		{"truncate function attached in DO", `do $$begin create trigger x after insert on public.t for each row execute function public.meaning_vectors_embedding_truncate(); end$$;`, 1},
		{"truncate function attached by dynamic text", `do $$begin execute 'create trigger x after insert on public.t for each row execute function public.meaning_vectors_embedding_truncate()'; end$$;`, 1},
		{"truncate function named by a format value", `do $$begin execute format('create trigger x after insert on public.t for each row execute function %I()', 'meaning_vectors_embedding_truncate'); end$$;`, 1},
		{"no header waiver", "-- migration-locks: safe because no fixture rows\ncreate function f() returns void language sql as 'truncate t';", 1},
		{"unknown function language", `create function f() returns integer language plpython3u as 'return 1';`, 1},
		{"opaque function language", `create function f(cstring) returns boolean language internal as 'boolin';`, 1},
		{"unknown DO language", `do language plpython3u $$pass$$;`, 1},
		{"unreadable SQL body", `create function f() returns integer language sql as 'not valid SQL';`, 1},
		{"unreadable PL body", `create function f() returns integer language plpgsql as $$begin if then; end$$;`, 1},
		{"unreadable migration", `this is not SQL;`, 1},
		{"savepoint", `savepoint before_work; select 1;`, 2},
		{"release", `release savepoint before_work;`, 2},
		{"rollback to", `rollback to savepoint before_work;`, 2},
		{"begin transaction", `begin; select 1; commit;`, 2},
		{"start transaction", `start transaction;`, 2},
		{"commit", `commit;`, 2},
		{"rollback", `rollback;`, 2},
		{"prepare transaction", `prepare transaction 'x';`, 2},
		{"commit prepared", `commit prepared 'x';`, 2},
		{"rollback prepared", `rollback prepared 'x';`, 2},
		{"transaction setting", `set transaction isolation level serializable;`, 2},
		{"DO commit", `do $$begin commit; end$$;`, 2},
		{"procedure rollback", `create procedure p() language plpgsql as $$begin rollback; end$$;`, 2},
		{"repeated timeout", `set local lock_timeout = '600ms'; set local lock_timeout = '500ms'; alter table t add column x integer;`, 3},
		{"late timeout", `select 1; set local lock_timeout = '500ms';`, 3},
		{"SET after other SET", `set work_mem = '8MB'; set lock_timeout = '500ms';`, 3},
		{"set_config timeout", `select set_config('lock_timeout', '500ms', true);`, 3},
		{"qualified set_config timeout", `select pg_catalog.set_config('LOCK_TIMEOUT', '500ms', false);`, 3},
		{"computed set_config name", `select set_config('lock_' || 'timeout', '500ms', true);`, 3},
		{"named set_config", `select set_config(setting_name => 'lock_timeout', new_value => '500ms', is_local => true);`, 3},
		{"reset timeout", `reset lock_timeout;`, 3},
		{"reset after the first set", `set local lock_timeout = '500ms'; alter table t add column x integer; reset lock_timeout;`, 3},
		{"reset all", `reset all;`, 3},
		{"discard all", `discard all;`, 3},
		{"role timeout", `alter role current_user set lock_timeout = '500ms';`, 3},
		{"database timeout", `alter database test set lock_timeout = '500ms';`, 3},
		{"body SET", `create function f() returns void language plpgsql as $$begin set lock_timeout = '5s'; end$$;`, 3},
		{"body SET LOCAL", `create function f() returns void language plpgsql as $$begin set local lock_timeout = '5s'; end$$;`, 3},
		{"body set_config", `create function f() returns void language plpgsql as $$begin perform set_config('lock_timeout', '5s', true); end$$;`, 3},
		{"SQL body set_config", `create function f() returns text language sql as $$select set_config('lock_timeout', '5s', true)$$;`, 3},
		{"atomic body set_config", `create function f() returns text language sql begin atomic return set_config('lock_timeout', '5s', true); end;`, 3},
		{"scalar default timeout", `create function f() returns void language plpgsql as $$declare v text := set_config('lock_timeout','5s',true); begin return; end$$;`, 3},
		{"omitted record default timeout", `create function f() returns void language plpgsql as $$declare r record := set_config('lock_timeout','5s',true); begin return; end$$;`, 3},
		{"rowtype default timeout", `create function f() returns void language plpgsql as $$declare r public.t%rowtype := set_config('lock_timeout','5s',true); begin return; end$$;`, 3},
		{"DO timeout", `do $$begin set local lock_timeout = '500ms'; end$$;`, 3},
		{"pg_settings update", `update pg_catalog.pg_settings set setting = '500ms' where name = 'lock_timeout';`, 3},
		{"pg_settings update in a PL/pgSQL body", `create function f() returns void language plpgsql as $$begin update pg_settings set setting = '0' where name = 'lock_timeout'; end$$;`, 3},
		{"pg_settings update of another setting in an SQL body", `create function f() returns void language sql as $$update pg_catalog.pg_settings set setting = '8MB' where name = 'work_mem'$$;`, 3},
		{"computed set_config name in a body", `create function f() returns void language plpgsql as $$begin perform set_config('lock_' || 'timeout', '5s', true); end$$;`, 3},
		{"repeated statement timeout", `set local statement_timeout = '1s'; set statement_timeout = '500ms';`, 3},
		{"repeated statement timeout ignores case", `set "STATEMENT_TIMEOUT" = '1s'; set statement_timeout = '500ms';`, 3},
		{"repeated lock timeout after pair", `set lock_timeout = '400ms'; set statement_timeout = '1s'; set lock_timeout = '300ms';`, 3},
		{"repeated statement timeout after pair", `set statement_timeout = '1s'; set lock_timeout = '400ms'; set statement_timeout = '500ms';`, 3},
		{"late statement timeout", `select 1; set local statement_timeout = '1s';`, 3},
		{"statement timeout after unrelated setting", `set work_mem = '8MB'; set statement_timeout = '1s';`, 3},
		{"statement timeout separated from lock timeout", `set lock_timeout = '400ms'; select 1; set statement_timeout = '1s';`, 3},
		{"lock timeout separated from statement timeout", `set statement_timeout = '1s'; select 1; set lock_timeout = '400ms';`, 3},
		{"unrelated setting separates timeouts", `set lock_timeout = '400ms'; set work_mem = '8MB'; set statement_timeout = '1s';`, 3},
		{"later-session role setting is not a leading request setting", `alter role current_user set statement_timeout = '30s'; set local statement_timeout = '1s';`, 3},
		{"later-session setting separates request timeouts", `set lock_timeout = '400ms'; alter database test set statement_timeout = '30s'; set statement_timeout = '1s';`, 3},
		{"reset statement timeout", `reset statement_timeout;`, 3},
		{"reset statement timeout after lock timeout", `set local lock_timeout = '400ms'; reset statement_timeout;`, 3},
		{"reset lock timeout after statement timeout", `set local statement_timeout = '1s'; reset lock_timeout;`, 3},
		{"reset statement timeout after pair", `set statement_timeout = '1s'; set lock_timeout = '400ms'; reset statement_timeout;`, 3},
		{"leading lock timeout default", `set lock_timeout = default; select 1;`, 3},
		{"leading local lock timeout default", `set local lock_timeout to default; select 1;`, 3},
		{"leading statement timeout default", `set statement_timeout = default; select 1;`, 3},
		{"leading local statement timeout default", `set local statement_timeout to default; select 1;`, 3},
		{"second leading timeout default", `set local lock_timeout = '400ms'; set local statement_timeout = default; select 1;`, 3},
		{"late statement timeout default", `select 1; set statement_timeout = default;`, 3},
		{"statement timeout set_config", `select set_config('statement_timeout', '1s', true);`, 3},
		{"qualified statement timeout set_config", `select pg_catalog."set_config"('STATEMENT_TIMEOUT', '1s', false);`, 3},
		{"cast literal statement timeout set_config", `select set_config('statement_timeout'::text, '1s', true);`, 3},
		{"named statement timeout set_config", `select set_config(setting_name => 'statement_timeout', new_value => '1s', is_local => true);`, 3},
		{"computed statement timeout set_config name", `select set_config('statement_' || 'timeout', '1s', true);`, 3},
		{"computed unrelated set_config name", `select set_config('work_' || 'mem', '8MB', true);`, 3},
		{"system lock timeout", `alter system set lock_timeout = '400ms';`, 3},
		{"role lock timeout reset", `alter role current_user reset lock_timeout;`, 3},
		{"database lock timeout reset", `alter database test reset lock_timeout;`, 3},
		{"system lock timeout reset", `alter system reset lock_timeout;`, 3},
		{"role lock timeout default", `alter role current_user set lock_timeout = default;`, 3},
		{"database lock timeout default", `alter database test set lock_timeout = default;`, 3},
		{"system lock timeout default", `alter system set lock_timeout = default;`, 3},
		{"role reset all includes lock timeout", `alter role current_user reset all;`, 3},
		{"database reset all includes lock timeout", `alter database test reset all;`, 3},
		{"system reset all includes lock timeout", `alter system reset all;`, 3},
		{"dynamic role reset all includes lock timeout", `do $$begin execute format('alter role %I reset all', current_user); end$$;`, 3},
		{"body statement timeout SET", `create function f() returns void language plpgsql as $$begin set statement_timeout = '5s'; end$$;`, 3},
		{"body statement timeout SET LOCAL", `create function f() returns void language plpgsql as $$begin set local statement_timeout = '5s'; end$$;`, 3},
		{"body statement timeout SET DEFAULT", `create function f() returns void language plpgsql as $$begin set statement_timeout = default; end$$;`, 3},
		{"body statement timeout RESET", `create function f() returns void language plpgsql as $$begin reset statement_timeout; end$$;`, 3},
		{"body statement timeout set_config", `create function f() returns void language plpgsql as $$begin perform set_config('statement_timeout', '5s', true); end$$;`, 3},
		{"SQL body statement timeout SET", `create function f() returns void language sql as $$set statement_timeout = '5s'$$;`, 3},
		{"SQL body statement timeout set_config", `create function f() returns text language sql as $$select set_config('statement_timeout', '5s', true)$$;`, 3},
		{"atomic body statement timeout SET", `create function f() returns void language sql begin atomic set local statement_timeout = '5s'; end;`, 3},
		{"atomic body statement timeout set_config", `create function f() returns text language sql begin atomic return set_config('statement_timeout', '5s', true); end;`, 3},
		{"SQL return statement timeout set_config", `create function f() returns text return set_config('statement_timeout', '5s', true);`, 3},
		{"scalar default statement timeout", `create function f() returns void language plpgsql as $$declare v text := set_config('statement_timeout','5s',true); begin return; end$$;`, 3},
		{"record default statement timeout", `create function f() returns void language plpgsql as $$declare r record := set_config('statement_timeout','5s',true); begin return; end$$;`, 3},
		{"rowtype default statement timeout", `create function f() returns void language plpgsql as $$declare r public.t%rowtype := set_config('statement_timeout','5s',true); begin return; end$$;`, 3},
		{"procedure statement timeout", `create procedure p() language plpgsql as $$begin set local statement_timeout = '5s'; end$$;`, 3},
		{"DO statement timeout", `do $$begin set local statement_timeout = '1s'; end$$;`, 3},
		{"DO statement timeout set_config", `do $$begin perform set_config('statement_timeout', '1s', true); end$$;`, 3},
		{"computed unrelated set_config name in a body", `create function f() returns void language plpgsql as $$begin perform set_config('work_' || 'mem', '8MB', true); end$$;`, 3},
		{"statement timeout pg_settings update", `update pg_catalog.pg_settings set setting = '1s' where name = 'statement_timeout';`, 3},
		{"unrelated pg_settings update", `update pg_settings set setting = '8MB' where name = 'work_mem';`, 3},
		{"body statement timeout pg_settings update", `create function f() returns void language plpgsql as $$begin update pg_settings set setting = '0' where name = 'statement_timeout'; end$$;`, 3},
		{"scoped timeout does not admit a body timeout", `create function f() returns void language plpgsql set statement_timeout = '30s' as $$begin set local statement_timeout = '1s'; end$$;`, 3},
		{"dynamic trigger template", `do $$begin execute format('create trigger x after insert on public.t for each row execute function %I()', 'meaning_vectors_embedding_' || 'truncate'); end$$;`, 4},
		{"dynamic routine definition", `do $$begin execute 'create function f() returns void language sql as ''truncate t'''; end$$;`, 4},
		{"dynamic SQL from a variable", `do $$declare command text := 'alter table t add column x integer'; begin execute command; end$$;`, 4},
		{"dynamic second statement", `do $$begin execute 'alter table t add column x integer; truncate t'; end$$;`, 4},
		{"dynamic other statement", `do $$begin execute 'truncate t'; end$$;`, 4},
		{"dynamic unreadable statement", `do $$begin execute 'alter table t add'; end$$;`, 4},
		{"dynamic %s from a text variable", `do $$declare h text := '1'; begin execute format('alter table t add constraint c check (id < %s)', h); end$$;`, 4},
		{"dynamic %s from an expression", `do $$declare h integer := 1; begin execute format('alter table t add constraint c check (id < %s)', h::text || ')'); end$$;`, 4},
		{"dynamic %s from a name declared twice", `do $$declare h integer := 1; begin declare h text := '1'; begin execute format('alter table t add constraint c check (id < %s)', h); end; end$$;`, 4},
		{"dynamic value with no argument", `do $$declare h integer := 1; begin execute format('alter table t add constraint c check (id between %s and %s)', h); end$$;`, 4},
		{"dynamic template that names lock_timeout", `do $$begin execute format('alter role %I set lock_timeout = %L', current_user, '5s'); end$$;`, 4},
		{"dynamic SET of lock_timeout", `do $$begin execute 'set local lock_timeout = ''500ms'''; end$$;`, 4},
		{"dynamic ALTER ROLE with lock_timeout as the literal setting name", `do $$begin execute format('alter role %I set %I = %L', current_user, 'lock_timeout', '0'); end$$;`, 4},
		{"dynamic ALTER ROLE with a setting name from a text variable", `do $$declare setting text := 'statement_timeout'; begin execute format('alter role %I set %I = %L', current_user, setting, '0'); end$$;`, 4},
		{"dynamic ALTER ROLE with a computed setting name", `do $$begin execute format('alter role %I set %I = %L', current_user, 'statement_' || 'timeout', '0'); end$$;`, 4},
		{"dynamic literal role lock timeout", `do $$begin execute 'alter role current_user set lock_timeout = ''400ms'''; end$$;`, 4},
		{"dynamic literal role lock timeout reset", `do $$begin execute 'alter role current_user reset lock_timeout'; end$$;`, 4},
		{"dynamic SET of statement timeout", `do $$begin execute 'set local statement_timeout = ''1s'''; end$$;`, 4},
		{"dynamic database statement timeout stays unsupported", `do $$begin execute 'alter database test set statement_timeout = ''30s'''; end$$;`, 4},
		{"dynamic system statement timeout stays unsupported", `do $$begin execute 'alter system set statement_timeout = ''30s'''; end$$;`, 4},
		{"dynamic reset with a computed setting name", `do $$declare setting text := 'statement_timeout'; begin execute format('alter role %I reset %I', current_user, setting); end$$;`, 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			migration := pgmigrate.Migration{Name: "20261227000100_guard_fixture.up.sql", SQL: strings.ReplaceAll(test.sql, `\n`, "\n")}
			assertGuardResult(t, checkMigrationForm(migration), test.guard, migration.Name)
		})
	}
	if *guardCorpus != "" {
		t.Run("source corpus", func(t *testing.T) { readGuardCorpus(t, *guardCorpus) })
	}
}

func readGuardCorpus(t *testing.T, root string) {
	migrations, err := pgmigrate.Load(os.DirFS(root), ".")
	if err != nil {
		t.Fatal(err)
	}
	refused := 0
	for _, migration := range migrations {
		err := checkMigrationForm(migration)
		if err == nil {
			continue
		}
		refused++
		switch migration.Name {
		case "20261212052520_meaning_vectors.up.sql", "20261220063613_vector_0_8_7.up.sql", "20261221081302_text_trees_partitioned.up.sql":
			t.Logf("predicted refusal: %v", err)
		default:
			t.Errorf("refusal that no census predicted: %v", err)
		}
	}
	t.Logf("read %d migrations, refused %d", len(migrations), refused)
}

func assertGuardResult(t *testing.T, err error, guard int, source string) {
	t.Helper()
	if guard == 0 {
		if err != nil {
			t.Fatalf("supported form refused: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("unsupported form admitted; want guard %d refusal", guard)
	}
	var refusal *guardRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("refusal loses its structured guard/source/reason/remedy: %v", err)
	}
	if refusal.Guard != guard || !strings.Contains(refusal.Source, source) || refusal.Reason == "" || refusal.Remedy == "" {
		t.Fatalf("refusal=%+v; want guard=%d, source containing %q, reason and remedy", refusal, guard, source)
	}
}

const guardTruncateFixture = `
create table public.meaning_vectors (id integer);
create table public.embeddings (id integer);
create function public.meaning_vectors_embedding_truncate() returns trigger
language plpgsql as $$
begin
  truncate public.meaning_vectors;
  return null;
end;
$$;
create trigger meaning_vectors_truncate after truncate on public.embeddings
for each statement execute function public.meaning_vectors_embedding_truncate();`

func TestCatalogSyntaxGuards(t *testing.T) {
	ctx, conn := guardCatalogDatabase(t)
	assertGuardResult(t, checkCatalogForms(ctx, conn), 0, "")
	for _, test := range []struct {
		name   string
		change string
		guard  int
		source string
	}{
		{"exact truncate pin", "", 0, ""},
		{"second function with the pinned body", `create function public.second_truncate() returns trigger
language plpgsql as $$
begin
  truncate public.meaning_vectors;
  return null;
end;
$$;`, 1, "second_truncate"},
		{"additional unreachable strong routine", `create function public.hidden() returns void language plpgsql as $$begin if false then alter table public.embeddings add column x integer; end if; end$$;`, 1, "hidden"},
		{"uncalled REINDEX routine", `create function public.hidden() returns void language plpgsql as $$begin reindex table public.embeddings; end$$;`, 1, "hidden"},
		{"uncalled CLUSTER routine", `create function public.hidden() returns void language plpgsql as $$begin cluster public.embeddings; end$$;`, 1, "hidden"},
		{"uncalled REFRESH routine", `create function public.hidden() returns void language plpgsql as $$begin refresh materialized view public.absent; end$$;`, 1, "hidden"},
		{"different schema routine", `create schema private; create function private.hidden() returns void language sql as $$truncate public.embeddings$$;`, 1, "private.hidden"},
		{"unreachable routine timeout", `create function public.hidden() returns void language plpgsql as $$begin set local lock_timeout = '5s'; end$$;`, 3, "hidden"},
		{"unreachable routine set_config", `create function public.hidden() returns void language plpgsql as $$begin perform set_config('lock_timeout', '5s', true); end$$;`, 3, "hidden"},
		{"unreachable routine pg_settings update", `create function public.hidden() returns void language plpgsql as $$begin update pg_settings set setting = '0' where name = 'lock_timeout'; end$$;`, 3, "hidden"},
		{"record default timeout", `create function public.hidden() returns void language plpgsql as $$declare r record := set_config('lock_timeout','5s',true); begin return; end$$;`, 3, "hidden"},
		{"scoped routine setting", `create function public.owner_lock_legacy_registration() returns trigger language plpgsql set lock_timeout = '5s' as $$begin insert into public.embeddings values (1); return new; end$$;`, 0, ""},
		{"unrelated routine settings", `create function public.ordinary() returns integer language sql set search_path = public set work_mem = '8MB' as $$select 1$$;`, 0, ""},
		{"SQL atomic catalog body", `create function public.ordinary() returns integer language sql begin atomic select 1; return 2; end;`, 0, ""},
		{"extension implementation boundary", `create function public.extension_owned() returns void language plpgsql as $$begin truncate public.embeddings; end$$; alter extension plpgsql add function public.extension_owned();`, 0, ""},
		{"unreachable routine statement timeout", `create function public.hidden() returns void language plpgsql as $$begin set local statement_timeout = '5s'; end$$;`, 3, "hidden"},
		{"unreachable routine statement timeout set_config", `create function public.hidden() returns void language plpgsql as $$begin perform set_config('statement_timeout', '5s', true); end$$;`, 3, "hidden"},
		{"record default statement timeout", `create function public.hidden() returns void language plpgsql as $$declare r record := set_config('statement_timeout','5s',true); begin return; end$$;`, 3, "hidden"},
		{"scoped routine statement timeout", `create function public.ordinary() returns integer language plpgsql set statement_timeout = '30s' as $$begin return 1; end$$;`, 0, ""},
		{"scoped routine both timeouts", `create function public.ordinary() returns integer language sql set statement_timeout = '30s' set lock_timeout = '5s' as $$select 1$$;`, 0, ""},
		{"extension-owned routine statement timeout", `create function public.extension_owned() returns void language plpgsql as $$begin set local statement_timeout = '5s'; end$$; alter extension plpgsql add function public.extension_owned();`, 0, ""},
		{"pin body drift", `create or replace function public.meaning_vectors_embedding_truncate() returns trigger language plpgsql as $$begin truncate public.embeddings; return null; end$$;`, 1, "meaning_vectors_embedding_truncate"},
		{"pin safe body drift", `create or replace function public.meaning_vectors_embedding_truncate() returns trigger language plpgsql as $$begin return null; end$$;`, 1, "meaning_vectors_embedding_truncate"},
		{"pin config drift", `alter function public.meaning_vectors_embedding_truncate() set work_mem = '8MB';`, 1, "meaning_vectors_embedding_truncate"},
		{"pin timeout drift", `alter function public.meaning_vectors_embedding_truncate() set lock_timeout = '5s';`, 1, "meaning_vectors_embedding_truncate"},
		{"pin security drift", `alter function public.meaning_vectors_embedding_truncate() security definer;`, 1, "meaning_vectors_embedding_truncate"},
		{"pin function absent", `drop function public.meaning_vectors_embedding_truncate() cascade;`, 0, ""},
		{"pin trigger missing", `drop trigger meaning_vectors_truncate on public.embeddings;`, 0, ""},
		{"pin only an INSERT row trigger on another table", `drop trigger meaning_vectors_truncate on public.embeddings; create trigger hidden_row after insert on public.meaning_vectors for each row execute function public.meaning_vectors_embedding_truncate();`, 1, "meaning_vectors_embedding_truncate"},
		{"pin trigger disabled", `alter table public.embeddings disable trigger meaning_vectors_truncate;`, 1, "meaning_vectors_embedding_truncate"},
		{"pin trigger replica", `alter table public.embeddings enable replica trigger meaning_vectors_truncate;`, 1, "meaning_vectors_embedding_truncate"},
		{"pin trigger always", `alter table public.embeddings enable always trigger meaning_vectors_truncate;`, 1, "meaning_vectors_embedding_truncate"},
		{"pin trigger renamed", `alter trigger meaning_vectors_truncate on public.embeddings rename to unexpected;`, 1, "meaning_vectors_embedding_truncate"},
		{"pin wrong table", `drop trigger meaning_vectors_truncate on public.embeddings; create trigger meaning_vectors_truncate after truncate on public.meaning_vectors for each statement execute function public.meaning_vectors_embedding_truncate();`, 1, "meaning_vectors_embedding_truncate"},
		{"pin row trigger", `create trigger hidden_row after insert on public.embeddings for each row execute function public.meaning_vectors_embedding_truncate();`, 1, "meaning_vectors_embedding_truncate"},
		{"pin extra attachment", `create trigger hidden_statement after truncate on public.meaning_vectors for each statement execute function public.meaning_vectors_embedding_truncate();`, 1, "meaning_vectors_embedding_truncate"},
		{"pin trigger arguments", `drop trigger meaning_vectors_truncate on public.embeddings; create trigger meaning_vectors_truncate after truncate on public.embeddings for each statement execute function public.meaning_vectors_embedding_truncate('extra');`, 1, "meaning_vectors_embedding_truncate"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, guardTruncateFixture+test.change); err != nil {
				t.Fatal(err)
			}
			assertGuardResult(t, checkCatalogForms(ctx, tx), test.guard, test.source)
		})
	}
	t.Run("added definition never gets prefix exception", func(t *testing.T) {
		assertGuardResult(t, checkMigrationForm(pgmigrate.Migration{Name: "added.up.sql", SQL: guardTruncateFixture}), 1, "added.up.sql")
	})
	t.Run("PostgreSQL refuses a direct call of the unattached function", func(t *testing.T) {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, guardTruncateFixture+`drop trigger meaning_vectors_truncate on public.embeddings;`); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, `select public.meaning_vectors_embedding_truncate()`)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "0A000" {
			t.Fatalf("direct call error=%v, want SQLSTATE 0A000", err)
		}
	})
}

func guardCatalogDatabase(t *testing.T) (context.Context, *pgx.Conn) {
	t.Helper()
	dsn := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is required for the tiny catalog guard database")
	}
	ctx := testwait.Context(t)
	url := testdb.DatabaseOn(t, dsn, "", "migration_guard_")
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(cleanup); err != nil {
			t.Errorf("close catalog guard connection: %v", err)
		}
	})
	var major int
	if err := conn.QueryRow(ctx, "select current_setting('server_version_num')::integer / 10000").Scan(&major); err != nil {
		t.Fatal(err)
	}
	if major != 18 {
		t.Fatalf("PostgreSQL major=%d, want 18", major)
	}
	return ctx, conn
}
