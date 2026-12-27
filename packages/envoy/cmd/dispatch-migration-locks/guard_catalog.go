package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const embeddingTruncateDefinition = `CREATE OR REPLACE FUNCTION public.meaning_vectors_embedding_truncate()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
begin
  truncate public.meaning_vectors;
  return null;
end;
$function$
`

var embeddingTruncateName = regexp.MustCompile(`\bmeaning_vectors_embedding_truncate\b`)

const embeddingTruncateTrigger = "create trigger meaning_vectors_truncate after truncate on public . embeddings " +
	"for each statement execute function public . meaning_vectors_embedding_truncate ( )"

func (s guardSource) refuseEmbeddingTruncate(reason string) error {
	return &guardRefusal{
		Guard:  1,
		Source: string(s),
		Reason: reason,
		Remedy: "use another function: only meaning_vectors_truncate, after TRUNCATE for each statement on public.embeddings, may run meaning_vectors_embedding_truncate",
	}
}

func (s guardSource) checkEmbeddingTruncateUse(statement sqlStatement) error {
	words, err := s.words(statement.text)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(words, embeddingTruncateName.MatchString) || strings.Join(words, " ") == embeddingTruncateTrigger ||
		statement.node.GetDropStmt().GetRemoveType() == pg_query.ObjectType_OBJECT_FUNCTION {
		return nil
	}
	return s.refuseEmbeddingTruncate("it names meaning_vectors_embedding_truncate, whose TRUNCATE the migration can leave unrun")
}

const catalogRoutines = `
	select n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')',
		pg_get_functiondef(p.oid),
		(select coalesce(bool_and(tn.nspname = 'public' and c.relname = 'embeddings' and t.tgname = 'meaning_vectors_truncate'
				and t.tgtype = 32 and t.tgenabled = 'O' and not t.tgisinternal and t.tgqual is null and t.tgnargs = 0), true)
			from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace tn on tn.oid = c.relnamespace
			where t.tgfoid = p.oid)
	from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	where p.oid >= 16384 and p.prokind <> 'a'
		and not exists (select 1 from pg_depend d
			where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	order by 1`

type catalogRoutine struct {
	Name                  string
	Definition            string
	OnlyEmbeddingTruncate bool
}

func checkCatalogForms(ctx context.Context, q pgmigrate.Querier) error {
	rows, err := q.Query(ctx, catalogRoutines)
	if err != nil {
		return fmt.Errorf("read the catalog's routines: %w", err)
	}
	routines, err := pgx.CollectRows(rows, pgx.RowToStructByPos[catalogRoutine])
	if err != nil {
		return fmt.Errorf("read the catalog's routines: %w", err)
	}
	for _, routine := range routines {
		source := guardSource("catalog routine " + routine.Name)
		if routine.Definition == embeddingTruncateDefinition {
			if !routine.OnlyEmbeddingTruncate {
				return source.refuseEmbeddingTruncate("a trigger other than its known one runs its TRUNCATE")
			}
			continue
		}
		if routine.Name == "public.meaning_vectors_embedding_truncate()" {
			return source.refuseEmbeddingTruncate("its definition, language or configuration differs from the pinned function")
		}
		statements, err := source.parse(routine.Definition)
		if err != nil {
			return err
		}
		for _, statement := range statements {
			if err := source.checkRoutine(statement.text, statement.node.GetCreateFunctionStmt()); err != nil {
				return err
			}
		}
	}
	return nil
}
