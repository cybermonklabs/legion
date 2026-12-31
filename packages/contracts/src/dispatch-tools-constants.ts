import type { GraphNode, paths } from "./dispatch-api.generated";
import { SEARCH_RESULT_KINDS } from "./dispatch-api-constants";
import { goTrimSpace } from "./go-blank";

export const ASK_URGENCIES = ["low", "med", "high", "blocking"] as const;

export const ISSUE_COMPONENTS_MODES = ["inherit", "explicit", "none"] as const;

export const NODE_VISIBILITIES = ["project", "author"] as const satisfies readonly NonNullable<
  GraphNode["visibility"]
>[];
export type NodeVisibility = (typeof NODE_VISIBILITIES)[number];

export const DISPATCH_BLOCK_UNITS = 32000;

export const DISPATCH_EVENT_BODY_MAX = 32000;

export const MAX_COMMENT_MENTIONS = 10;

export const SEARCH_QUERY_MAX = 1000;

export const PRIORITY_SCHEDULING =
  "Board rank orders admission, the merge window and the next issue. Numeric priority does not. " +
  "These P0 effects remain until a later change retires them: P0 starts bypass ordinary start limits, subject to a separate P0 cap, " +
  "and P0 work uses the high model-gateway class. " +
  "A holder's resolved priority decides which cap counts it and which gateway class it gets. ";

type SearchKindParameter = NonNullable<
  NonNullable<paths["/api/v1/search/results"]["get"]["parameters"]["query"]>["kind"]
>[number];

export const SEARCH_KINDS = SEARCH_RESULT_KINDS satisfies readonly SearchKindParameter[];

export const SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS = 250;
export const SEARCH_OWN_WINDOW_COMMENT_WINDOWS = 50;

export const ISSUE_STATUSES = [
  "triage",
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
  "done",
] as const;

export function isIssueStatus(value: string): value is IssueStatus {
  return (ISSUE_STATUSES as readonly string[]).includes(value);
}

export type IssueStatus = (typeof ISSUE_STATUSES)[number];

export const PROJECT_KEY_PATTERN = /^[A-Z][A-Z0-9]{1,9}$/;

export const PATH_KEEPS_BYTES =
  "--path <file> in the CLI, under a name with a non-Markdown extension. If the name has no extension, use a path that does not end in .md or .markdown. A .md or .markdown name always imports as Markdown. Ignore trailing numeric extensions: rows.jsonl.1 uses .jsonl and Plan v1.2 has no extension";

export const ARTIFACT_NAME_EXISTS_RULE =
  'To save a file that you keep, upload it whole with the token of the version it came from: --precondition-json \'{"document":"sha256:…"}\'. ' +
  "The dispatch doc-read or the upload of that version printed that token. " +
  "If you do not have it, or you ran dispatch doc-edit since, read the document and compare it with that version. " +
  "Put each difference in your file, deletions too, and use the token of that read. " +
  "If your file came from no version of this document, choose another name, or add your text to that read. " +
  "To change a few words, use dispatch doc-edit.";

function artifactKindWord(kind: string): string {
  return { doc: "document", file: "file", image: "picture" }[kind] ?? kind;
}

export function fileNameExistsRule(kind: string, statesToken: boolean): string {
  const what = artifactKindWord(kind);
  const head = `Uploading under this name replaces the existing ${what} with a new version.`;
  if (!statesToken) {
    return `${head} This version has no token. Read it again with dispatch doc-read, then use --force alone if it still has no token.`;
  }
  return `${head} Pass the token of the version your file came from in --precondition-json '{"document":"<token>"}'. If you do not have it, or on PRECONDITION_FAILED, read the ${what} with dispatch doc-read, put its changes in yours, and use the token of that read.`;
}

export function artifactKindConflictRule(held: string, upload: string): string {
  return `Choose another name. The name holds a ${artifactKindWord(held)} and this upload is a ${artifactKindWord(upload)}.`;
}

export const ARTIFACT_ATTRIBUTE_SPELLING_RULE =
  "Different attribute order or escaping in a typed block is allowed only if the attribute values stay the same. " +
  'For example, run="true && true" and run="true &amp;&amp; true" have the same value. ' +
  "If Dispatch would reorder any attributes, an accepted upload sends the full text as Dispatch would store it. " +
  "It names each block whose attribute order changed. Otherwise it sends the text as written.";

export const ARTIFACT_STORED_TEXT_RULE =
  "The command checks how Dispatch stores inline Markdown, including --content-file. Markdown from --path skips the spelling check. " +
  "Use line feeds, not carriage returns. Dispatch adds a missing final line feed. " +
  `${ARTIFACT_ATTRIBUTE_SPELLING_RULE} ` +
  "The command refuses other spelling changes and lists each line that differs. " +
  "Resend the displayed text only if it is complete. If it is cut, correct the original and resend the full text. " +
  `To preserve the original bytes, upload with ${PATH_KEEPS_BYTES}.`;

const EXTENSION = /^[\p{L}\p{M}\p{N}_+-]{1,32}$/u;

export function uploadStoredName(name: string): string {
  return goTrimSpace(name);
}

export function uploadExtensionOf(name: string): string | undefined {
  const trimmed = uploadStoredName(name);
  let end = trimmed.length;
  while (end > 0) {
    const dot = trimmed.lastIndexOf(".", end - 1);
    if (dot < 0 || dot + 1 === end) return undefined;
    let at = dot + 1;
    while (at < end) {
      const code = trimmed.charCodeAt(at);
      if (code < 48 || code > 57) break;
      at++;
    }
    if (at < end) {
      const part = trimmed.slice(dot + 1, end);
      return EXTENSION.test(part) ? part : undefined;
    }
    end = dot;
  }
  return undefined;
}

const MARKDOWN_EXTENSION = /^(md|markdown)$/i;

export function uploadTypeFrom(name: string): "markdown" | "name" | "path" {
  const extension = uploadExtensionOf(name);
  if (extension === undefined) return "path";
  return MARKDOWN_EXTENSION.test(extension) ? "markdown" : "name";
}

export function pathKeepsBytesOf(name: string): boolean {
  return uploadTypeFrom(name) !== "markdown";
}

export const STEP_KINDS = ["step", "retro", "merge"] as const;

export const STEP_RESULTS = ["passed", "failed", "stopped"] as const;

export const PLANNED_STEP_STATES = ["not started", "running", ...STEP_RESULTS] as const;

export const STEP_INPUT_CODE = "STEP_INPUT";
export const STEP_WRITER_CODE = "STEP_WRITER";
export const STEP_OTHER_ISSUE_CODE = "STEP_OTHER_ISSUE";

export const PLAN_INPUT_CODE = "PLAN_INPUT";
export const PLAN_OTHER_ISSUE_CODE = "PLAN_OTHER_ISSUE";

export const STEP_AGENT_TEXT_PATTERN = /^[!-~]{1,128}$/;

export const STEP_AGENT_TEXT_RULE_WORDS = "printable ASCII with no space, from 1 to 128 characters";

export const STEP_TASK_MAX = 64;

export const STEP_TASK_PATTERN = new RegExp(`^[a-z0-9][a-z0-9-]{0,${STEP_TASK_MAX - 1}}$`);

export const STEP_TASK_RULE_WORDS = `lowercase letters, digits and hyphens, starting with a letter or a digit, at most ${STEP_TASK_MAX} bytes`;

export const COMMIT_ID_SHA1 = "sha1";
export const COMMIT_ID_SHA256 = "sha256";

export const COMMIT_ID_FORMATS = [
  { name: COMMIT_ID_SHA1, hexLength: 40 },
  { name: COMMIT_ID_SHA256, hexLength: 64 },
] as const;

export const COMMIT_ID_PATTERN = new RegExp(
  `^(?:${COMMIT_ID_FORMATS.map(({ hexLength }) => `[0-9a-f]{${hexLength}}`).join("|")})$`
);

export const COMMIT_ID_RULE_WORDS = COMMIT_ID_FORMATS.map(({ name, hexLength }, index) =>
  index === 0
    ? `${hexLength} lowercase hex characters`
    : `${hexLength} for a ${name.replace(/^sha/, "SHA-")} repository`
).join(", or ");
