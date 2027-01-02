#include "postgres.h"

#include "common/pg_prng.h"
#include "fmgr.h"
#include "tcop/utility.h"

PG_MODULE_MAGIC;

static ProcessUtility_hook_type previous_hook;

static void
build_index(PlannedStmt *statement, const char *query, bool read_only_tree,
            ProcessUtilityContext context, ParamListInfo params,
            QueryEnvironment *environment, DestReceiver *destination,
            QueryCompletion *completion)
{
    ProcessUtility_hook_type next = previous_hook ? previous_hook : standard_ProcessUtility;
    Node *command = statement->utilityStmt;
    const char *method = IsA(command, IndexStmt) ? castNode(IndexStmt, command)->accessMethod : NULL;
    if (method == NULL || strcmp(method, "hnsw") != 0) {
        next(statement, query, read_only_tree, context, params, environment, destination, completion);
        return;
    }

    /* pgvector chooses graph levels with PostgreSQL's noncryptographic backend PRNG. */
    pg_prng_state saved = pg_global_prng_state;
    pg_prng_seed(&pg_global_prng_state, 1);
    PG_TRY();
    {
        next(statement, query, read_only_tree, context, params, environment, destination, completion);
    }
    PG_FINALLY();
    {
        pg_global_prng_state = saved;
    }
    PG_END_TRY();
}

void
_PG_init(void)
{
    previous_hook = ProcessUtility_hook;
    ProcessUtility_hook = build_index;
}
