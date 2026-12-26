import { Y } from "@legion/proof-editor/sync-wire";

import type { Artifact } from "../web/src/api/types";
import { baseUrl, userHeaders } from "./api";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { containsUpdate, FRAGMENT, readStored } from "./witness/shadow";
import { processHook } from "./witness/surfaces";

export interface DocumentApi {
  readonly process: DispatchProcess;
}

async function expectHookNoContent(
  what: string,
  process: DispatchProcess,
  answer: Promise<{ readonly status: number; readonly body: unknown }>
): Promise<void> {
  const { body, status } = await answer;
  if (status !== 204) {
    throw new Error(`${what} on ${process} answered ${status}: ${JSON.stringify(body)}`);
  }
}

export async function setDocumentDeleteFlag(
  process: DispatchProcess,
  value: "off" | "on" | `project:${string}`
): Promise<void> {
  await expectHookNoContent(
    `setting the document delete flag to ${value}`,
    process,
    processHook(process, "PUT", "/api/v1/artifacts/_test/document-delete-flag", {
      body: { value },
    })
  );
}

export async function documentRemovalRequest(
  { process }: DocumentApi,
  id: string,
  action: "delete" | "restore"
): Promise<Response> {
  const url = `/api/v1/artifacts/${encodeURIComponent(id)}${action === "restore" ? "/restores" : ""}`;
  return fetch(new URL(url, baseUrl), {
    headers: { ...(await userHeaders("alice", process)), ...pinnedTo(process) },
    method: action === "delete" ? "DELETE" : "POST",
  });
}

async function removeWrittenDocument(
  api: DocumentApi,
  id: string,
  action: "delete" | "restore",
  want: number
): Promise<void> {
  const answer = await documentRemovalRequest(api, id, action);
  const body = await answer.text();
  if (answer.status !== want) {
    throw new Error(`${action} of ${id} on ${api.process} answered ${answer.status}: ${body}`);
  }
}

export function deleteWrittenDocument(api: DocumentApi, id: string): Promise<void> {
  return removeWrittenDocument(api, id, "delete", 204);
}

export function restoreWrittenDocument(api: DocumentApi, id: string): Promise<void> {
  return removeWrittenDocument(api, id, "restore", 200);
}

export interface IssueDocument {
  readonly artifact: Artifact;
  readonly id: string;
  readonly key: string;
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
  await expectHookNoContent(
    `the safe-delete switches ${JSON.stringify(switches)}`,
    process,
    processHook(process, "PUT", "/api/v1/artifacts/_test/safe-delete", { body: switches })
  );
}

export async function servesSafeDelete(process: DispatchProcess): Promise<boolean> {
  const { status } = await processHook(process, "PUT", "/api/v1/artifacts/_test/safe-delete", {
    body: {},
  });
  return status === 204;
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

export async function readCompleteStoredDocument(id: string): Promise<Y.Doc> {
  const { above, doc, rows } = await readStored(id);
  if (above !== 0) {
    doc.destroy();
    throw new Error(`UNKNOWN: ${id} has ${above} stored updates above the checkpoint ceiling`);
  }
  if (rows.length === 0) {
    doc.destroy();
    throw new Error(`UNKNOWN: doc_updates returned no stored rows for ${id}`);
  }
  return doc;
}

export async function storedText(id: string): Promise<string> {
  const doc = await readCompleteStoredDocument(id);
  try {
    return documentText(doc);
  } finally {
    doc.destroy();
  }
}

export async function storedHolds(id: string, update: Uint8Array): Promise<boolean> {
  const doc = await readCompleteStoredDocument(id);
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
