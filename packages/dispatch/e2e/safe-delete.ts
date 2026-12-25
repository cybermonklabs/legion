import { Y } from "@legion/proof-editor/sync-wire";

import type { Artifact } from "../web/src/api/types";
import type { DispatchProcess } from "./harness-processes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { containsUpdate, FRAGMENT, readStored } from "./witness/shadow";
import { processHook } from "./witness/surfaces";

export interface DocumentApi {
  readonly process: DispatchProcess;
}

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

export function deleteDocument(api: DocumentApi, id: string): Promise<void> {
  return writeDeleteMark(api, id, "mark");
}

export function restoreDocument(api: DocumentApi, id: string): Promise<void> {
  return writeDeleteMark(api, id, "clear");
}

export interface IssueDocument {
  readonly artifact: Artifact;
  readonly id: string;
  readonly key: string;
}

export async function restoreAnnounced(api: DocumentApi, document: IssueDocument): Promise<void> {
  await restoreDocument(api, document.id);
  await appendIssueEvent(document.key, "artifact.restored", { artifact: document.artifact });
}

export interface SafeDeleteSwitches {
  readonly capability_check_off?: boolean;
  readonly count_check_open_flag_only?: boolean;
  readonly delete_count_fence_off?: boolean;
  readonly earlier_page_close_4410?: boolean;
  readonly fail_next_append?: string;
  readonly generation_check_off?: boolean;
  readonly hold_off_artifact?: string;
}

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

export async function servesSafeDelete(process: DispatchProcess): Promise<boolean> {
  const { status } = await processHook(process, "PUT", "/api/v1/artifacts/_test/safe-delete", {
    body: {},
  });
  return status === 204;
}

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

export async function seedUnknownIssueEvent(
  key: string,
  type: string,
  payload: Record<string, unknown>
): Promise<string> {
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

export async function storedText(id: string): Promise<string> {
  const { doc } = await readStored(id);
  try {
    return documentText(doc);
  } finally {
    doc.destroy();
  }
}

export async function storedHolds(id: string, update: Uint8Array): Promise<boolean> {
  const { doc } = await readStored(id);
  try {
    return containsUpdate(doc, update);
  } finally {
    doc.destroy();
  }
}

export async function newestVersionMarkdown(id: string): Promise<string> {
  if (!/^[0-9a-f-]{36}$/u.test(id)) throw new Error(`${id} is not a document id`);
  return sql(
    `select markdown from artifact_versions where artifact_id = '${id}' order by number desc limit 1`
  );
}
