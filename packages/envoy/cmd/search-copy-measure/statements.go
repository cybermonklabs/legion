package main

import "embed"

//go:embed sql/*.sql
var searchSQL embed.FS

//go:embed sql/rls/*.sql sql/rls/SOURCES.tsv
var rowSecuritySQL embed.FS

func mustRead(name string) string {
	text, err := searchSQL.ReadFile("sql/" + name)
	if err != nil {
		panic(err)
	}
	return string(text)
}

var (
	engineSQL          = mustRead("engine.sql")
	screenSQL          = mustRead("screen.sql")
	pickWideSQL        = mustRead("pick-wide.sql")
	pickWideWithout    = mustRead("pick-wide-without.sql")
	pickNarrowSQL      = mustRead("pick-narrow.sql")
	pickNarrowWithout  = mustRead("pick-narrow-without.sql")
	rankSQL            = mustRead("rank.sql")
	keyedPageSQL       = mustRead("keyed-page.sql")
	countKeysSQL       = mustRead("count-keys.sql")
	readScanSettings   = []string{"set local client_connection_check_interval = '1s'", "set local pg_textsearch.memtable_cache_enabled = off"}
	readPlanSettings   = "set local enable_seqscan = off; set local enable_bitmapscan = off; set local enable_sort = off; set local default_text_search_config = 'pg_catalog.english'; set local plan_cache_mode = force_custom_plan"
	readPlanReset      = "set local enable_seqscan to default; set local enable_bitmapscan to default; set local enable_sort to default; set local default_text_search_config to default; set local plan_cache_mode to default"
	savePlanCacheMode  = `select pg_catalog.set_config('search_copy_measure.plan_cache_mode_before', pg_catalog.current_setting('plan_cache_mode'), true)`
	localSetting       = `select pg_catalog.set_config($1, $2, true)`
	restorePlanCache   = `select pg_catalog.set_config('plan_cache_mode', pg_catalog.current_setting('search_copy_measure.plan_cache_mode_before'), true)`
	viewerSettingsSQL  = `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_person', $2, true), set_config('dispatch.viewer_session', $3, true), set_config('dispatch.viewer_project', $4, true), set_config('dispatch.viewer_open', $5, true)`
	headlineOptions    = "MaxWords=24, MinWords=12, MaxFragments=1"
	searchKindDepth    = 100
	searchFusionK      = 60
	searchTotalCap     = int64(1000)
	maxScreenRounds    = 50
	maxCountRounds     = 50
	measurePerson      = "copy-measure@example.invalid"
	applicationName    = "search-copy-measure"
	projectSizesSQL    = `select s.project_key, count(*)::bigint from public.search_items s where s.project_key is not null group by s.project_key order by 2 desc, 1`
	projectKeysSQL     = `select p.key from public.projects p order by p.key`
	anyPrivateSQL      = `select exists (select from public.projects p where p.visibility = 'private')`
	searchItemCountSQL = `select count(*)::bigint from public.search_items`
)
