import { readFileSync } from "node:fs";

import { sql } from "./psql";

const factsOfHandWrittenRows = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/store/storetest/facts/hand_written_rows.sql",
    import.meta.url
  ),
  "utf8"
);

/** Makes the stack's database give each comment, question and follower that a test inserts by hand its node and its facts. */
async function loadFactsOfHandWrittenRows(): Promise<void> {
  await sql(`do $load$ begin
    perform pg_advisory_xact_lock(hashtext('by_hand'));
    if not exists (select from pg_trigger where tgname = 'hand_written_facts') then execute $rows$${factsOfHandWrittenRows}$rows$; end if;
  end $load$`);
}

/** Is sql, for statements that insert comments, questions or followers. A statement that names node_kind gets no facts. */
export async function insertItems(...statements: string[]): Promise<string> {
  await loadFactsOfHandWrittenRows();
  return sql(...statements);
}

/** Runs a statement that calls by_hand.settle, or that changes the time, the author, a document or the project of comments or questions, and makes the graph say what the rows say then. */
export async function changeItems(statement: string): Promise<void> {
  await loadFactsOfHandWrittenRows();
  await sql("begin", statement, "select by_hand.follow_rows()", "commit");
}
