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
      "Without a token or --force, it checks rules for new documents, including duplicate block IDs. With either, a dry run can pass a duplicate ID the upload refuses. " +
      "The dry run does not check whether the name exists. A pass does not guarantee the upload succeeds. " +
      "If Dispatch cannot check a nonempty text or Markdown file, the dry run passes with a warning. Empty inline text needs no server check.",
    description:
      "Attach a document, picture or file to an issue or project, or save a file that you keep as the next version of one. Use dispatch doc-edit to change some words of a live document. " +
      `${ARTIFACT_SOURCE_RULE} Without --path, missing or blank content cannot replace an existing artifact, even with --force and a token.\n\n` +
      'To save a file that you keep, upload the whole file with --precondition-json \'{"document":"sha256:…"}\' and the `Document token:` of the version it came from. The token needs no --force. ' +
      "Blocks that did not change keep their IDs and comments. The result prints the new `Document token:` for the next save. " +
      "It prints none if the document changed after the upload or the token could not be read.\n\n" +
      "Update your file before the save if you do not have that token, if you ran dispatch doc-edit since, or on PRECONDITION_FAILED. " +
      "PRECONDITION_FAILED means that somebody changed the artifact or commented on it after that token, and nothing was written. " +
      "To update your file, read the document and compare it with the version your file came from. " +
      "That is the read that you made your file from, or dispatch doc-read --version <n> where an upload printed version <n>. " +
      "Put each difference in your file, deletions too. Ignore the states and answers of asks, which only a version shows. " +
      "Of a document that dispatch doc-read prints, leave out the last `Document token:` or `Content:` line above the comments and all lines after it. Of a file, leave out the lines up to the first empty one. " +
      "If no text differs, a comment changed the token, so leave your file as it is. Then save with the token of that read. " +
      "A new token with your old file removes what others wrote, and Dispatch does not refuse it.\n\n" +
      "If the owner holds nothing under the name, the command refuses the token and uploads nothing. " +
      "For a first upload, omit the token. If the latest version of a file or picture has no token, use --force alone. " +
      "A replacement without a token does not check which version it replaces. " +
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
      project: z.string().describe("Project key for an unlinked document.").optional(),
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
          "Without a token, write the next version and do not check the version it replaces. Use it only where dispatch doc-read of a file or picture prints no token, to replace a document that answers DOC_SCHEMA, or where a refusal names it. The command checks the text before checking for an existing name."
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
