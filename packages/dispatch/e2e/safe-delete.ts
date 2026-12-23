/** What the safe delete's cross-build rows (e2e/cross-build.multiprocess.e2e.ts, "safe delete: ")
 *  share: a document's delete and restore, the safe-delete switches, its removal or restore event, and the
 *  reads of what Postgres holds of a document, its stored updates (`doc_updates`) and its newest
 *  version.
 *
 *  This build serves no delete that marks a written document, so `deleteDocument` and
 *  `restoreDocument` write and clear the mark through the delete-mark test hook
 *  (`api/safe_delete_test_hooks.go`), in SQL as the delete and the restore write it. Every hook
 *  here runs on the one process it names, on that process's own port (`processHook`,
 *  e2e/witness/surfaces.ts): the round-robin proxy sends a `/_test/` request to both processes,
 *  which would append an event twice, and an earlier build's process serves none of these hooks. */

import { Y } from "@legion/proof-editor/sync-wire";

import type { Artifact } from "../web/src/api/types";
import type { DispatchProcess } from "./harness-processes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { containsUpdate, FRAGMENT, readStored } from "./witness/shadow";
import { processHook } from "./witness/surfaces";

/** The process a delete or a restore goes to. */
export interface DocumentApi {
  readonly process: DispatchProcess;
}

/** Fails, naming `what`, unless `process` answered the hook `want`. */
async function hookAnswered(
  what: string,
  process: DispatchProcess,
  want: number,
  answer: Promise<{ readonly status: number; readonly body: unknown }>
): Promise<unknown> {
  const { body, status } = await answer;
  if (status !== want) {
    throw new Error(`${what} on ${process} answered ${status}: ${JSON.stringify(body)}`);
  }
  return body;
}

async function writeDeleteMark(api: DocumentApi, id: string, action: "mark" | "clear") {
  await hookAnswered(
    `the delete mark's ${action} of ${id}`,
    api.process,
    204,
    processHook(api.process, "POST", `/api/v1/artifacts/${id}/_test/delete-mark`, {
      body: { action },
    })
  );
}

/** Deletes the document `id` as a delete of a written document does: marks it deleted and raises
 *  its count of deletes by one, which every process's room of it hears. */
export function deleteDocument(api: DocumentApi, id: string): Promise<void> {
  return writeDeleteMark(api, id, "mark");
}

/** Not a restore: appends no event. Clears the mark of the document `id` and keeps its count of
 *  deletes, in SQL as a restore does, and appends nothing beside it, so a page that read the
 *  document while it was marked is told nothing; a row that restores a document a page has open
 *  restores it with `restoreAnnounced`. TestTwoBuildsS1WritesNoDeleteMark
 *  (packages/envoy/cmd/dispatch) needs this clear alone: it clears a document's mark this way and
 *  then finds no `artifact.restored` in the database. */
export function restoreDocument(api: DocumentApi, id: string): Promise<void> {
  return writeDeleteMark(api, id, "clear");
}

/** An issue's document as a restore's event carries it: its id, its issue's key, and the document
 *  as its upload answered it. */
export interface IssueDocument {
  readonly artifact: Artifact;
  readonly id: string;
  readonly key: string;
}

/** Restores the issue's document `document` as the restore of a build that marked deletes did:
 *  clears its mark and keeps its count (`restoreDocument`), then appends the `artifact.restored`
 *  that restore appended beside it (e2e/acceptance/document-delete.sh's `unmark` writes the same
 *  two). A page of the issue reads the document again on that event (web/src/api/event-refresh.ts),
 *  and nothing else has it do so: a page whose own read met the mark holds that 410, and its
 *  deleted page waits at "Loading document…" for good, though the document is live again. */
export async function restoreAnnounced(api: DocumentApi, document: IssueDocument): Promise<void> {
  await restoreDocument(api, document.id);
  await appendIssueEvent(document.key, "artifact.restored", { artifact: document.artifact });
}

/** The safe delete's test switches (`safedeletehooks.Settings`), by the names the hook takes. */
export interface SafeDeleteSwitches {
  readonly capability_check_off?: boolean;
  readonly delete_count_fence_off?: boolean;
  readonly earlier_page_close_4410?: boolean;
  readonly fail_next_append?: string;
  readonly generation_check_off?: boolean;
  readonly hold_off_artifact?: string;
}

/** Sets every safe-delete switch of `process` at once: one `switches` leaves out is turned back
 *  on. `setSafeDeleteSwitches(process, {})` is production's settings. */
export async function setSafeDeleteSwitches(
  process: DispatchProcess,
  switches: SafeDeleteSwitches
): Promise<void> {
  await hookAnswered(
    `the safe-delete switches ${JSON.stringify(switches)}`,
    process,
    204,
    processHook(process, "PUT", "/api/v1/artifacts/_test/safe-delete", { body: switches })
  );
}

/** Whether `process` serves the safe-delete switches, as every build with the hold does and no
 *  earlier build does. */
export async function servesSafeDelete(process: DispatchProcess): Promise<boolean> {
  const { status } = await processHook(process, "PUT", "/api/v1/artifacts/_test/safe-delete", {
    body: {},
  });
  return status === 204;
}

/** Appends to the issue `key`, on Dispatch A through the `_test/events` hook, an event of `type`,
 *  one of `artifact.removed` and `artifact.restored`, with `payload`. Answers the event's id. The
 *  hook takes no other type (the eventtypes rule forbids a server route that writes an off-contract
 *  type); a row that needs an event of a type no build knows uses `seedUnknownIssueEvent`. */
export async function appendIssueEvent(
  key: string,
  type: string,
  payload: Record<string, unknown>
): Promise<string> {
  const event = (await hookAnswered(
    `the event ${type} on ${key}`,
    "a",
    201,
    processHook("a", "POST", `/api/v1/issues/${key}/_test/events`, { body: { payload, type } })
  )) as { readonly id: string };
  return event.id;
}

/** Seeds into the issue `key`, in the shared database, an event of `type` with `payload`, as a
 *  later build's server would store it, and answers the event's id. It writes the row the test
 *  process, not a server route, so an off-contract `type` reaches the page without the server's own
 *  code ever writing one (the eventtypes rule reads non-test server code only). It allocates the
 *  issue's next seq and sets the author, as the server's own append does. */
export async function seedUnknownIssueEvent(
  key: string,
  type: string,
  payload: Record<string, unknown>
): Promise<string> {
  // The final SELECT returns the ID without psql's INSERT command tag.
  const id = await sql(
    `with next as (update issues set last_seq = last_seq + 1 where key = ${sqlLiteral(key)} returning last_seq),
          inserted as (
            insert into events (issue_key, seq, type, actor, payload, notify, created_at)
            select ${sqlLiteral(key)}, last_seq, ${sqlLiteral(type)}, '{"kind":"user","id":"alice"}'::jsonb, ${sqlLiteral(JSON.stringify(payload))}::jsonb, false, now()
            from next
            returning id
          )
     select id from inserted`
  );
  const eventId = id.trim();
  if (!/^[1-9][0-9]*$/u.test(eventId))
    throw new Error(`seedUnknownIssueEvent: ${eventId} is not a positive event id`);
  return eventId;
}

/** The text of `doc`'s editor fragment: each top-level block's text, a line each. */
export function documentText(doc: Y.Doc): string {
  const textOf = (node: unknown): string => {
    if (node instanceof Y.XmlText) {
      const runs: { readonly insert: unknown }[] = node.toDelta();
      return runs.map(({ insert }) => (typeof insert === "string" ? insert : "")).join("");
    }
    if (node instanceof Y.XmlElement) return node.toArray().map(textOf).join("");
    return "";
  };
  return doc.getXmlFragment(FRAGMENT).toArray().map(textOf).join("\n");
}

/** The text of the document `id` as Postgres stores it, read as a load reads it (`readStored`). */
export async function storedText(id: string): Promise<string> {
  const { doc } = await readStored(id);
  try {
    return documentText(doc);
  } finally {
    doc.destroy();
  }
}

/** Whether the stored updates of the document `id` hold all of `update`. */
export async function storedHolds(id: string, update: Uint8Array): Promise<boolean> {
  const { doc } = await readStored(id);
  try {
    return containsUpdate(doc, update);
  } finally {
    doc.destroy();
  }
}

/** The markdown of the newest version of the document `id`, or "" where it has none. */
export async function newestVersionMarkdown(id: string): Promise<string> {
  if (!/^[0-9a-f-]{36}$/u.test(id)) throw new Error(`${id} is not a document id`);
  return sql(
    `select markdown from artifact_versions where artifact_id = '${id}' order by number desc limit 1`
  );
}
