import { readFileSync } from "node:fs";

import { sql, sqlAt } from "./psql";

const factsOfHandWrittenRows = new URL(
  "../../envoy/internal/dispatch/store/storetest/facts/hand_written_rows.sql",
  import.meta.url
);

async function loadFactsOfHandWrittenRows(execute = sql): Promise<void> {
  const facts = readFileSync(factsOfHandWrittenRows, "utf8");
  await execute(`do $load$ begin
    perform pg_advisory_xact_lock(hashtext('by_hand'));
    if not exists (select from pg_trigger where tgname = 'hand_written_facts') then execute $rows$${facts}$rows$; end if;
  end $load$`);
}

export async function insertItems(...statements: string[]): Promise<string> {
  await loadFactsOfHandWrittenRows();
  return sql(...statements);
}

export async function insertItemsAt(database: string, ...statements: string[]): Promise<string> {
  const execute = (...commands: string[]) => sqlAt(database, commands);
  await loadFactsOfHandWrittenRows(execute);
  return execute(...statements);
}

export async function changeItems(statement: string): Promise<void> {
  await loadFactsOfHandWrittenRows();
  await sql("begin", statement, "select by_hand.follow_rows()", "commit");
}
