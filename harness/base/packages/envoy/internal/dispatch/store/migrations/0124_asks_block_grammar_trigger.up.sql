-- 0124_asks_block_grammar_trigger.up.sql
-- replaces: 0124_asks_block_grammar_trigger.up.sql sha256:1f484f1624cd80c95d57f82353d987244ad2ac2da93ce020732978a80bb4e499
-- An ask whose question holds `#b-`, written by any build, is owed an index with the block grammar
-- (0121's block_grammar_owed). Its own migration, so the transaction holds asks' lock alone
-- (0076's precedent).
--
-- This migration attaches `block_grammar_owe` to `asks`, `after insert or update of question`. A
-- build that predates the grammar does not index the owed rows itself. Adding the trigger takes
-- `SHARE ROW EXCLUSIVE` on `asks` alone; a write waits while a read does not. It touches no row.
-- replaces: 0124_asks_block_grammar_trigger.up.sql sha256:e7897f89aee4a4e60e2340b884514ea996c92864f56d6a56fafae43be8b43d6e
create trigger asks_block_grammar_owed after insert or update of question on asks
  for each row when (new.question like '%#b-%') execute function block_grammar_owe('ask');
