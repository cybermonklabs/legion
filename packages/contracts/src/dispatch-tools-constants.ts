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
  "Numeric levels do not order delivery rank. " +
  "The admission line, the merge window and the next issue follow board rank. " +
  "The following P0 effects remain until a later change retires them: " +
  "starts bypass the ordinary admission cap and measured-signal limits subject to a separate P0 bound, " +
  "and a holder's resolved level determines which cap counts it. ";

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
  "path (--path <file>), which stores the file as its bytes, unchanged, under a name whose extension is not .md or .markdown, whatever the path, and under a name with no extension when the path, as the command resolves it, does not end in .md or .markdown (a name whose extension is .md or .markdown makes the upload Markdown whatever its path; a name's trailing extensions of the digits 0 to 9 alone do not count, so rows.jsonl.1 reads as .jsonl and Plan v1.2 as no extension)";

export const ARTIFACT_NAME_EXISTS_RULE =
  'An upload under the name of a document the owner already holds is refused: it writes that document\'s next version, over the text it holds. Change a document with dispatch doc-edit. To write the next version, send the upload again with force (--force) and the token of the version it replaces (--precondition-json \'{"document":"sha256:…"}\', the token dispatch doc-read prints).';

function artifactKindWord(kind: string): string {
  return { doc: "document", file: "file", image: "picture" }[kind] ?? kind;
}

export function fileNameExistsRule(kind: string, statesToken: boolean): string {
  const what = artifactKindWord(kind);
  const head = `An upload under the name of a ${what} the owner already holds is refused: it writes that ${what}'s next version, over the bytes it holds.`;
  if (!statesToken) {
    return `${head} The version standing under the name states no token, so an upload naming one is refused: to write the next version, read the ${what} again with dispatch doc-read, then send the upload again with force (--force) alone.`;
  }
  return `${head} To write the next version, send the upload again with force (--force) and the token of the version you read: --precondition-json '{"document":"<the Document token your own dispatch doc-read of the ${what} printed>"}'. A version written since that read refuses it 409 PRECONDITION_FAILED: read the ${what} again before you replace it.`;
}

export function artifactKindConflictRule(held: string, upload: string): string {
  return `This upload is a ${artifactKindWord(upload)}, and the name holds a ${artifactKindWord(held)}: Dispatch keeps one kind under one name, so this upload cannot be its next version, with force or without. Give the upload another name.`;
}

export const ARTIFACT_ATTRIBUTE_SPELLING_RULE =
  "If Dispatch would store a different attribute value, the upload refuses the text. " +
  "Differences in a typed block's attribute order or escaping do not cause a refusal if the values stay the same. " +
  'In a check block, run="true && true" and run="true &amp;&amp; true" give run the same value. ' +
  "For text the upload accepts, if no block's attribute order differs, the upload sends the text as written. " +
  "If any block's attribute order differs, the upload sends the whole text as Dispatch stores it. " +
  "The output names each block whose attribute order changed.";

export const ARTIFACT_STORED_TEXT_RULE = `content and content-file hold text Dispatch stores as Markdown, and a text the store would write under another spelling is refused. ${ARTIFACT_ATTRIBUTE_SPELLING_RULE} A refusal names the first difference: a changed line by the attribute or the word that differs, a word of more than 200 characters by a window from its first character that differs, and a line the store adds or drops by a quote cut at 200 characters, each cut named. The refusal prints the text Dispatch stores: send that text. A name without the extension .md or .markdown has a second way out, which keeps the text as it was written: send it as a file with ${PATH_KEEPS_BYTES}.`;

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

export const COMMIT_ID_PATTERN = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;

export const COMMIT_ID_RULE_WORDS = "40 lowercase hex characters, or 64 for a SHA-256 repository";
