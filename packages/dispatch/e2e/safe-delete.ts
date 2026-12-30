import { randomUUID } from "node:crypto";
import { open, rename, rm } from "node:fs/promises";
import { dirname, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import type { Y } from "@legion/proof-editor/sync-wire";

import type { Artifact } from "../web/src/api/types";
import { baseUrl, userHeaders } from "./api";
import { expectTimeout } from "./expect-timeout";
import { documentDeleteFlagVariables, stackValue } from "./harness-ports";
import {
  type DispatchProcess,
  harnessProcessCount,
  pinnedTo,
  serversHaveTestHooks,
} from "./harness-processes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { containsUpdate, documentText, readStored } from "./witness/shadow";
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

async function writeDocumentDeleteFlag(target: DispatchProcess, value: string): Promise<void> {
  const project = value.startsWith("project:") ? value.slice("project:".length) : "";
  if (value !== "off" && value !== "on" && PROJECT_KEY_PATTERN.exec(project)?.[0] !== project) {
    throw new Error(`The document delete flag must be off, on, or project:<KEY>: ${value}`);
  }
  const listener =
    harnessProcessCount === 1 ? "dispatch" : target === "a" ? "dispatchA" : "dispatchB";
  const variable = documentDeleteFlagVariables[listener];
  const path = stackValue(process.env, variable);
  if (!path) throw new Error(`${variable} must name the document delete flag file for ${target}`);

  const temporary = join(dirname(path), `.document-delete-${randomUUID()}`);
  const file = await open(temporary, "wx", 0o600);
  try {
    try {
      await file.writeFile(value);
    } finally {
      await file.close();
    }
    await rename(temporary, path);
  } catch (error) {
    await rm(temporary, { force: true });
    throw error;
  }
}

export async function setDocumentDeleteFlag(
  process: DispatchProcess,
  value: "off" | "on" | `project:${string}`
): Promise<void> {
  if (!serversHaveTestHooks) {
    await writeDocumentDeleteFlag(process, value);
    return;
  }
  await expectHookNoContent(
    `setting the document delete flag to ${value}`,
    process,
    processHook(process, "PUT", "/api/v1/artifacts/_test/document-delete-flag", {
      body: { value },
      timeoutMs: expectTimeout,
    })
  );
}

export function setTestDocumentMark(
  { process }: DocumentApi,
  id: string,
  action: "mark" | "clear"
): Promise<void> {
  return expectHookNoContent(
    `the delete mark's ${action} of ${id}`,
    process,
    processHook(process, "POST", `/api/v1/artifacts/${id}/_test/delete-mark`, {
      body: { action },
      timeoutMs: expectTimeout,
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
    processHook(process, "PUT", "/api/v1/artifacts/_test/safe-delete", {
      body: switches,
      timeoutMs: expectTimeout,
    })
  );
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

async function readCompleteStoredDocument(id: string): Promise<Y.Doc> {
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

export async function withStoredDocument<T>(id: string, read: (doc: Y.Doc) => T): Promise<T> {
  const doc = await readCompleteStoredDocument(id);
  try {
    return read(doc);
  } finally {
    doc.destroy();
  }
}

export function storedText(id: string): Promise<string> {
  return withStoredDocument(id, documentText);
}

export async function observeStoredText(
  id: string,
  found: (text: string) => boolean
): Promise<string> {
  const deadline = Date.now() + 5_000;
  for (;;) {
    const text = await storedText(id);
    if (found(text)) return text;
    if (Date.now() >= deadline) {
      throw new Error(`UNKNOWN: the expected edit for ${id} did not appear in doc_updates`);
    }
    await sleep(100);
  }
}

export function storedHolds(id: string, update: Uint8Array): Promise<boolean> {
  return withStoredDocument(id, (doc) => containsUpdate(doc, update));
}

export async function newestVersionMarkdown(id: string): Promise<string> {
  if (!/^[0-9a-f-]{36}$/u.test(id)) throw new Error(`${id} is not a document id`);
  return sql(
    `select markdown from artifact_versions where artifact_id = '${id}' order by number desc limit 1`
  );
}
