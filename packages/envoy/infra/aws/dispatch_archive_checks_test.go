//go:build natslive

package aws_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDispatchArchiveInventoryDetectsMissingDefinitions(t *testing.T) {
	entries, err := archiveParseInventory(`; Archive created at 2026-12-26
1; 3079 100 EXTENSION - vector 
2; 0 0 COMMENT - EXTENSION vector 
3; 3079 101 EXTENSION - pg_textsearch 
4; 0 0 COMMENT - EXTENSION pg_textsearch 
5; 3079 102 EXTENSION - btree_gin 
6; 1259 103 TABLE public issues dispatch
7; 0 103 TABLE DATA public issues dispatch
8; 1259 104 INDEX public required_deferred dispatch
9; 1259 105 INDEX public required_startup_bm25 dispatch
10; 1255 106 FUNCTION public neighbors(public.vector, integer) dispatch
`)
	require.NoError(t, err)
	require.Equal(t, 1, archiveTableCount(entries))
	require.True(t, archiveTOCHas(entries, "FUNCTION", "public", "neighbors(public.vector, integer)"))
	required := archiveRequiredObjects([]archiveCatalogObject{
		{Kind: "TABLE", Schema: "public", Name: "issues"},
	}, archiveLifecyclePlan{Objects: []archiveLifecycleObject{
		{Kind: "INDEX", Schema: "public", Name: "required_deferred", Origin: "deferred migration"},
		{Kind: "INDEX", Schema: "public", Name: "required_startup_bm25", Origin: "searchIndexes"},
	}})
	require.NoError(t, archiveInventoryComplete(required, entries))
	for _, name := range []string{"required_deferred", "required_startup_bm25"} {
		var omitted []archiveTOCEntry
		for _, entry := range entries {
			if entry.Name != name {
				omitted = append(omitted, entry)
			}
		}
		require.ErrorContains(t, archiveInventoryComplete(required, omitted), name)
	}
	for _, entry := range entries {
		want := entry.Kind == "EXTENSION" && (entry.Name == "vector" || entry.Name == "pg_textsearch") || entry.Kind == "COMMENT" && (entry.Name == "EXTENSION vector" || entry.Name == "EXTENSION pg_textsearch")
		require.Equal(t, want, archiveOmittedEntry(entry), entry)
	}
	_, err = archiveParseInventory("this is not an archive inventory")
	require.ErrorContains(t, err, "unreadable archive inventory")
}

func TestDispatchArchiveSchemaComparisonRejectsMissingDefinitions(t *testing.T) {
	const schema = "CREATE TABLE public.issues (id integer);\nCREATE INDEX required_deferred ON public.issues (id);\n"
	require.NoError(t, archiveSchemaDifference(schema, schema))
	require.ErrorContains(t, archiveSchemaDifference(schema, "CREATE TABLE public.issues (id integer);\n"), "line 2")
	require.ErrorContains(t, archiveSchemaDifference(schema, schema+"CREATE TABLE public.unexpected ();\n"), "line 3")
}
