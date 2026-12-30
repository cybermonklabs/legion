import { createHash } from "node:crypto";
import { type NativeJsonSource, readNativeJson } from "@legion/contracts/dispatch-api-v2";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import { matchesDispatchPath } from "./dispatch-route-path";
import { WRITE_ROWS } from "./dispatch-write-rows";
import {
  canonicalReportUUID,
  lowerExternalReference,
  lowerExternalRepoPart,
} from "./workflow-report-facts";

export const RAW_WRITE_REQUEST_HEADER = "X-Dispatch-Write-Request";
const RAW_WRITE_RECEIPT_HEADER = "X-Dispatch-Write-Receipt";

const RECEIPT = /^v1\.([A-Za-z0-9_-]+)\.([0-9a-f]{64})$/;
const EXTERNAL_REF = /^([^/\t\n\f\r ]+)\/([^/\t\n\f\r #]+)#([1-9][0-9]*)$/;
const PULL_URL =
  /^[hH][tT][tT][pP][sS]:\/\/[gG][iI][tT][hH][uU][bB]\.[cC][oO][mM]\/([A-Za-z0-9][A-Za-z0-9_-]{0,38})\/([A-Za-z0-9._-]+)\/pull\/([1-9][0-9]{0,8})$/;

const RAW_EDIT_SUCCESS = z.object({
  applied: z.number().int().nonnegative(),
  changed: z.boolean(),
  lost_ops: z.array(z.number().int().nonnegative()).nullable(),
  token: z.string().regex(/^sha256:[0-9a-f]{64}$/),
  unchanged_ops: z.array(z.number().int().nonnegative()).nullable(),
  version: z
    .object({
      authors: z.array(z.object({ kind: z.string(), id: z.string() })).nullable(),
      created_at: z.iso.datetime({ offset: true }),
      named: z.boolean(),
      number: z.number().int().positive(),
      summary: z.string().nullable(),
    })
    .nullable(),
  written: z.string(),
});

const RAW_ISSUE = /* @__PURE__ */ lazySchema("RAW_ISSUE", () =>
  WRITE_ROWS.issue.extend({
    external_links: z.array(z.object({ url: z.string() })).nullish(),
  })
);

export type RawWriteReceiptRoute =
  | { readonly kind: "issue" }
  | { readonly kind: "edit"; readonly directReference: string | undefined };

export function rawWriteReceiptRoute(
  segments: readonly string[]
): RawWriteReceiptRoute | undefined {
  if (matchesDispatchPath(segments, ["api", "v1", "issues"])) return { kind: "issue" };
  if (matchesDispatchPath(segments, ["api", "v1", "artifacts", null, "edits"]))
    return { kind: "edit", directReference: segments[3] };
  if (
    (segments[2] === "issues" || segments[2] === "projects") &&
    matchesDispatchPath(segments, ["api", "v1", segments[2], null, "artifacts", null, "edits"])
  )
    return { kind: "edit", directReference: undefined };
  return undefined;
}

export function rawIssueFacts(
  body: string
): { project: string; title: string; external: string } | undefined {
  try {
    const sources = new WeakMap<object, NativeJsonSource>();
    const input: unknown = readNativeJson(body, sources);
    if (input === null || typeof input !== "object" || sources.get(input)?.doubled !== false)
      return undefined;
    const facts = new Map<string, string>();
    for (const [name, value] of Object.entries(input)) {
      const field = name.toLowerCase();
      if (field !== "project" && field !== "title" && field !== "external") continue;
      if (facts.has(field) || (value != null && typeof value !== "string")) return undefined;
      facts.set(field, typeof value === "string" ? Buffer.from(value).toString("utf8") : "");
    }
    const project = goTrimSpace(facts.get("project") ?? "");
    const title = goTrimSpace((facts.get("title") ?? "").replace(/\r\n?/g, "\n"));
    return { project, title, external: facts.get("external") ?? "" };
  } catch {
    return undefined;
  }
}

function externalURLs(external: string): readonly string[] | undefined {
  const input = goTrimSpace(external);
  const pull = PULL_URL.exec(input);
  if (pull?.[0] === input && pull[2] !== "." && pull[2] !== "..") {
    const repository = `${pull[1]}/${pull[2]}`.toLowerCase();
    return [
      `https://github.com/${repository}/issues/${pull[3]}`,
      `https://github.com/${repository}/pull/${pull[3]}`,
    ];
  }
  const reference = EXTERNAL_REF.exec(input);
  if (reference?.[0] !== input || reference[1] === undefined || reference[2] === undefined)
    return undefined;
  const owner = lowerExternalRepoPart(reference[1]);
  const name = lowerExternalRepoPart(reference[2]).replace(/\.git$/, "");
  const repository = `${owner}/${name}`;
  return [
    `https://github.com/${repository}/issues/${reference[3]}`,
    `https://github.com/${repository}/pull/${reference[3]}`,
  ];
}

function issueMatches(resource: string, status: number, body: string, value: unknown): boolean {
  if (status !== 200 && status !== 201) return false;
  const result = RAW_ISSUE.safeParse(value);
  const facts = rawIssueFacts(body);
  if (
    !result.success ||
    facts === undefined ||
    result.data.key !== resource ||
    result.data.project !== facts.project
  )
    return false;
  const desiredTitle = facts.title === "" && facts.external !== "" ? facts.external : facts.title;
  if (status === 201 && result.data.title !== desiredTitle) return false;
  if (facts.external === "") return status === 201;
  const links = externalURLs(facts.external);
  return (
    links !== undefined &&
    result.data.external_links?.some(({ url }) => links.includes(lowerExternalReference(url))) ===
      true
  );
}

function editMatchesId(resource: string, directReference: string | undefined): boolean {
  if (canonicalReportUUID(resource) !== resource) return false;
  if (directReference === undefined) return true;
  const exact = canonicalReportUUID(directReference);
  if (exact !== undefined) return resource === exact;
  const prefix = directReference.toLowerCase();
  return /^[0-9a-f][0-9a-f-]{7,34}$/.exec(prefix)?.[0] === prefix && resource.startsWith(prefix);
}

function sha256(data: string | Uint8Array): string {
  return createHash("sha256").update(data).digest("hex");
}

export interface RawWriteReceiptRequest {
  readonly route: RawWriteReceiptRoute;
  readonly nonce: string;
  readonly url: URL;
  readonly body: string;
}

export function checkRawWriteReceipt(
  sent: RawWriteReceiptRequest,
  response: Response,
  bytes: Uint8Array,
  value: unknown
): { confirmed: boolean; artifact?: string; lostOps?: readonly number[] } {
  const header = response.headers.get(RAW_WRITE_RECEIPT_HEADER) ?? "";
  const parts = RECEIPT.exec(header);
  if (parts?.[0] !== header || parts[1] === undefined) return { confirmed: false };
  const resource = parts[1];
  const wanted = sha256(
    [
      "dispatch-raw-write-v1",
      sent.nonce,
      "POST",
      sent.url.pathname,
      sent.url.search.slice(1),
      resource,
      String(response.status),
      sha256(sent.body),
      sha256(bytes),
    ].join("\0")
  );
  if (parts[2] !== wanted) return { confirmed: false };
  if (sent.route.kind === "issue")
    return { confirmed: issueMatches(resource, response.status, sent.body, value) };
  if (response.status !== 200 || !editMatchesId(resource, sent.route.directReference))
    return { confirmed: false };
  const edit = RAW_EDIT_SUCCESS.safeParse(value);
  if (!edit.success) return { confirmed: false, artifact: resource };
  const { changed, version, lost_ops: lostOps } = edit.data;
  const confirmed = lostOps?.length === 0 || (!changed && version === null && lostOps === null);
  return { confirmed, artifact: resource, ...(lostOps === null ? {} : { lostOps }) };
}
