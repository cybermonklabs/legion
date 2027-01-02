import { MARKDOWN_DOCUMENT_MAX_BYTES } from "../dispatch-api-constants";
import {
  ARTIFACT_ATTRIBUTE_SPELLING_RULE,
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

export function dispatch_artifact() {
  return {
    name: "dispatch_artifact",
    order: 3800,
    example: { issue: "DSP-1", name: "design.md", content: "# Design\n" },
    dryRunHelp:
      "Validate the arguments and print them as JSON without uploading. The local Markdown byte checks also run without Dispatch. " +
      "For --content and --content-file, including stdin, the dry run refuses the same Markdown spelling changes as the upload. " +
      `${ARTIFACT_ATTRIBUTE_SPELLING_RULE} ` +
      "For a Markdown --path file, the dry run checks whether Dispatch accepts the file, not whether its spelling changes. " +
      "Without --force, it checks rules for new documents, including duplicate block IDs. With --force, a dry run can pass a duplicate ID the upload refuses. " +
      "The dry run does not check whether the name exists. A pass does not guarantee the upload succeeds. " +
      "If Dispatch cannot check a nonempty text or Markdown file, the dry run passes with a warning. Empty inline text needs no server check.",
    description:
      "Attach a document, picture or file to an issue or project. Use dispatch doc-edit to change part of a live document. " +
      `${ARTIFACT_SOURCE_RULE} Without --path, missing or blank content cannot replace an existing artifact, even with --force and a token.\n\n` +
      'To replace an entire artifact, use --force and --precondition-json \'{"document":"sha256:…"}\' with the `Document token:` from dispatch doc-read. ' +
      "Dispatch refuses a document replacement without a token with PRECONDITION_REQUIRED. " +
      "A file or picture replacement without a token does not check which version it replaces. On PRECONDITION_FAILED, read again before replacing. " +
      "For a first upload, omit the token. If a successful read of a file or picture reports no token, use --force alone. " +
      "Use a new name to change the kind, except for a file or picture at an issue's plan or Verification slug. Convert it by uploading Markdown with --force and no token.\n\n" +
      `A Markdown document can hold ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB. A file or picture can hold 25 MiB. ` +
      `The command and dry run check Markdown from --content-file (including stdin) and Markdown --path files before contacting Dispatch, ${ARTIFACT_DOCUMENT_BYTES_ORDER} ` +
      `${ARTIFACT_STORED_TEXT_RULE} ` +
      "On CAP_EXCEEDED for more than 65,536 weighted Markdown elements or too much stored text, shorten the document or split it. " +
      "Dispatch also refuses a replacement that grows the stored document beyond either limit. " +
      "Use each block ID at most once in the uploaded Markdown. In table rows, escape pipes inside cells as \\|, including in code. " +
      "A pipe after an even number of backslashes ends the cell. Dispatch refuses text in cells past the table width. " +
      "In each new or changed ask block, write its question in paragraphs, then at most one bullet list of options. " +
      CHECK_WRITE_RULES +
      PLAN_TASK_WRITE_RULES +
      `${OWNER_REFERENCE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key for an artifact that no issue holds.").optional(),
      name: z.string().describe(`Artifact filename shown in Dispatch. ${WRITE_RECIPIENTS_RULE}`),
      path: z
        .string()
        .describe(
          "Upload this local file. A .md or .markdown name makes a Markdown document. For a name without an extension, use the resolved path's extension. Ignore trailing numeric extensions in the name, not in the path. Other files keep their bytes."
        )
        .optional(),
      content: z
        .string()
        .describe(
          "Store this text as Markdown. Use a .md or .markdown name, or a name without an extension. Ignore trailing numeric extensions. " +
            "Use line feeds, not carriage returns. Dispatch adds a missing final line feed. " +
            `${ARTIFACT_ATTRIBUTE_SPELLING_RULE} ` +
            "If Dispatch would change other text, it refuses the upload and lists each line that differs. " +
            "Resend the displayed text only if the refusal shows it in full. If it says the text is cut, edit the original and resend the full text. " +
            "To keep the original bytes, upload with --path as a non-Markdown file."
        )
        .optional(),
      force: z
        .boolean()
        .describe(
          "Write the next version if the name already exists. The command checks the text before checking for an existing name."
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
}
