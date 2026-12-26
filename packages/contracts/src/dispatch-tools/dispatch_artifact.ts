import { MARKDOWN_DOCUMENT_MAX_BYTES } from "../dispatch-api-constants";
import {
  ARTIFACT_ATTRIBUTE_SPELLING_RULE,
  ARTIFACT_NAME_EXISTS_RULE,
  ARTIFACT_STORED_TEXT_RULE,
} from "../dispatch-tools-constants";
import {
  ARTIFACT_CONTENT_NAME_RULE,
  ARTIFACT_DOCUMENT_BYTES_ORDER,
  ARTIFACT_OWNER_AND_SOURCE_RULE,
  ARTIFACT_SOURCE_RULE,
  artifactProblem,
  CHECK_WRITE_RULES,
  type DispatchToolSpec,
  deleteCountArgument,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
  PLAN_TASK_WRITE_RULES,
  uploadPreconditionArgument,
  WRITE_RECIPIENTS_RULE,
} from "./shared";

export const dispatch_artifact = {
  name: "dispatch_artifact",
  order: 3800,
  example: { issue: "DSP-1", name: "design.md", content: "# Design\n" },
  dryRunHelp: `Before it asks Dispatch anything, and with Dispatch off too, it refuses with exit 1 a text past ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB, or holding a NUL character or a byte that is not UTF-8, whether it is read from --content-file, from stdin (--content-file -) or from a --path file Dispatch stores as a Markdown document, ${ARTIFACT_DOCUMENT_BYTES_ORDER} It refuses such a text once the flags are read, before it checks the arguments as the call would and before anything that needs Dispatch, as the call does. A --path file is such a Markdown file when the upload's name has the extension .md or .markdown, whatever the path, or has no extension and the path, as the command resolves it, ends in .md or .markdown. A name's trailing extensions of the digits 0 to 9 alone do not count (the name plan.md.1 reads as .md); a path counts only when it ends in .md or .markdown (the path plan.md.1 does not). For inline text, text from --content-file, or text from stdin, the dry run asks Dispatch how it would store the text (POST /api/v1/markdown/round-trip). If the upload would refuse that text for the text alone, for example because Dispatch would store it under another spelling, because it makes more elements than one write may, or because it holds markdown the parser refuses, the dry run reports the same refusal and exit code. ${ARTIFACT_ATTRIBUTE_SPELLING_RULE} For a Markdown file passed with --path, the dry run sends Dispatch the file's bytes (POST /api/v1/markdown/file-round-trip). The upload makes the same request before sending the file. If Dispatch refuses the file, the dry run reports the same refusal and exit code as the upload. The dry run does not refuse a --path file just because Dispatch would change its Markdown. Without force it also refuses what Dispatch refuses only of a new document, such as an ask block that breaks its content rule, a block id written twice, a check proved by CI that breaks its rules, or a rendering past the bytes one document holds; with force (--force), which may replace a document Dispatch judges by looser rules, it asks for none of those and checks the spelling Dispatch answers as for any text, so it passes with no warning a text the call can then refuse for one of those: under a name the owner does not hold, because the call uploads a new document; under a name the owner holds, because a replacement holds those rules for the blocks it adds or changes, and refuses a rendering that grows past the bytes one document holds over the version it replaces. It does not read whether the owner holds the name, which the call reads only after it checks the text: a text this check refuses is refused alike under a held name, and a text it passes the call without force still refuses under a held name, though the dry run passes it. Otherwise it prints the arguments as JSON. It stores nothing. For any other text but an empty one given inline, read from --content-file or from stdin, which it asks Dispatch nothing about and passes with no warning, when Dispatch cannot answer, or cannot check the text or the file, it says so on stderr and passes.`,
  description:
    "Attach a local file or inline text as an issue artifact or project document, or make an empty document from its name alone. Do not use it to edit a live document; use " +
    "dispatch doc-edit instead. Never upload a document's own name to change it (spec.md replaces the spec whole); edit it with dispatch doc-edit. " +
    `${ARTIFACT_SOURCE_RULE} ` +
    `${ARTIFACT_NAME_EXISTS_RULE} A call that stores nothing - no path, and content absent or blank - is refused under a held name even with force and a token, so a title typed twice never empties the document that holds it; that refusal names no token, since no token makes such a call one Dispatch takes. ` +
    `A markdown document is at most ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB and any other file at most 25 MiB. ` +
    "An upload that replaces a document the owner already holds under that name says which version it replaces: precondition.document takes the document token dispatch doc-read prints as `Document token: sha256:…`, and Dispatch checks it under the write's own lock. An upload that names none is taken for now without a check, since older dispatch commands cannot name one; name the token wherever the command can, because a later release refuses an upload naming none with 400 PRECONDITION_REQUIRED. A token behind the live document is refused with 409 PRECONDITION_FAILED. The refusal tells you to read the document again with dispatch doc-read, which prints the token the document carries now, and to upload again naming that token. An upload that replaces a file or a picture names the token of the version it replaces the same way, the `Document token:` line dispatch doc-read prints for its latest version, and any other token is refused with 409 PRECONDITION_FAILED; one naming none is taken unchecked. The command's refusal of a name the owner holds prints no token: for a file or a picture it names --force with the token your own dispatch doc-read printed, or --force alone where Dispatch states no token for the file, since such a Dispatch refuses a token on a file's upload; for an upload of another kind than the name holds (a declared Markdown upload is a document, PNG, JPEG, GIF or WebP bytes a picture, anything else a file) it names another name, since Dispatch refuses it under that name with 400 ARTIFACT_KIND_MISMATCH. A first upload under a name replaces no version, so it names none. " +
    `${ARTIFACT_CONTENT_NAME_RULE} ${ARTIFACT_STORED_TEXT_RULE} ` +
    `A text past ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB, or holding a NUL character or a byte that is not UTF-8, read from content-file, from stdin or from a Markdown path file, is refused once the flags are read, before the arguments are checked and before anything that needs Dispatch, by the call and its dry run alike, with Dispatch on or off, ${ARTIFACT_DOCUMENT_BYTES_ORDER} ` +
    `Markdown is also refused with 413 CAP_EXCEEDED when it makes more than 65,536 elements (a block weighs 3, and an empty list item, quote, footnote definition or typed block 3 more for the empty paragraph it holds; a table cell 4, a hard line break 3, an image 3, a piece of inline HTML 2, an autolink 2, a footnote reference 2; inline syntax, marks, lines of text and backslash escapes or character references 1 each), or when a new version would leave the document's stored markdown (what its text reads back as) longer than ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB or making more than 65,536 elements, and longer or heavier than before; shorten it or split it across documents. ` +
    "In a table row, write every | in a cell as \\|, in code too: a | after two backslashes ends the cell, and a row with more cells than its table is refused. " +
    "Markdown holding an ask block whose body breaks its content rule (one or more question paragraphs, then at most one bullet list of options, last) is refused with 400 INVALID_ASK_BLOCK; a new version of a document is held to it only for the asks it writes or changes. " +
    CHECK_WRITE_RULES +
    PLAN_TASK_WRITE_RULES +
    `${OWNER_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key for an unlinked document.").optional(),
    name: z.string().describe(`Artifact filename shown in Dispatch. ${WRITE_RECIPIENTS_RULE}`),
    path: z
      .string()
      .describe(`Local path to the file to upload. ${WRITE_RECIPIENTS_RULE}`)
      .optional(),
    content: z
      .string()
      .describe(
        `Inline text to store as a Markdown document, under a name whose extension is .md or .markdown or with none (trailing extensions of the digits 0 to 9 alone do not count). The command refuses a text the store would write under another spelling, a CR LF or a lone carriage return among them, which Dispatch stores as a line feed. A missing line feed at the end is not such a text: Dispatch adds one, and the upload goes on. ${ARTIFACT_ATTRIBUTE_SPELLING_RULE} The refusal names the first difference: a changed line by the attribute or the word that differs, a word of more than 200 characters by a window from its first character that differs, and a line the store adds or drops by a quote cut at 200 characters, each cut named. It prints the text Dispatch stores, which is the text to send.`
      )
      .optional(),
    force: z
      .boolean()
      .describe(
        "Write the next version of a document the owner already holds under this name; without it the upload of a name that exists is refused. The command checks the text first, so a text it refuses for the text alone gets that refusal, not this one."
      )
      .optional(),
    precondition: uploadPreconditionArgument(z),
    delete_count: deleteCountArgument(z),
    summary: z.string().describe("Optional version summary.").optional(),
  }),
  validation: {
    check: (value) => artifactProblem(value) === undefined,
    message: `${ARTIFACT_OWNER_AND_SOURCE_RULE} ${ARTIFACT_CONTENT_NAME_RULE}`,
    refusal: (value) => artifactProblem(value) ?? ARTIFACT_OWNER_AND_SOURCE_RULE,
  },
} as const satisfies DispatchToolSpec;
