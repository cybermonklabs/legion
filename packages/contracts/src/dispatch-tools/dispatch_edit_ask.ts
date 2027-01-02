import { ASK_URGENCIES, DISPATCH_ASK_OPTIONS_MAX } from "../dispatch-tools-constants";
import {
  ASK_BOUND_RULE,
  ASK_OPTIONS_CONTRACT,
  ASK_QUESTION_CONTRACT,
  type DispatchToolSpec,
  deleteCountArgument,
  RELEASE_ASK_OPTIONS,
} from "./shared";

export function dispatch_edit_ask() {
  return {
    name: "dispatch_edit_ask",
    order: 700,
    example: {
      ask: "01234567-0000-4000-8000-000000000001",
      question: "The release 4.2 migration review is scheduled for Monday. When should it ship?",
      ref: "dispatch://DSP-1/artifact/release-checklist",
      options: RELEASE_ASK_OPTIONS,
    },
    description:
      "Correct an open ask without changing the decision it asks for. Retract it and open a new ask if the decision changes. " +
      "Edit your own ask, or use a credential with the person scope to edit another author's ask. " +
      "Dispatch refuses edits to approval requests. Revise the document and use dispatch request-approval instead. " +
      "Dispatch keeps earlier wording in history. For an ask block, it changes only the fields you supply. " +
      "A change to an ask block, even to urgency alone, saves a new version. A changed spec needs approval. " +
      "Dispatch refuses text an ask block cannot preserve and names the field.",
    arguments: (z) => ({
      ask: z
        .string()
        .describe(
          "Full ask ID or dispatch:// ask link. An 8+ hex prefix must identify one of your open asks."
        ),
      question: z
        .string()
        .optional()
        .describe(`Replace the question. ${ASK_QUESTION_CONTRACT} ${ASK_BOUND_RULE}`),
      ref: z
        .string()
        .nullable()
        .optional()
        .describe(
          "Attach or replace the reference on an ask opened with dispatch ask. Use --clear-ref (null) to remove it, or omit both flags to keep it. For an ask block, edit the document. " +
            "An updated Dispatch server attaches the reference and adds a Ref: line only when the wording does not already cite it. " +
            "With an older Dispatch server, also send --question: the CLI then writes the Ref: line into the new wording. Without it, the edit is refused and nothing changes."
        ),
      images: z
        .array(z.string({ min: 1 }), { min: 1 })
        .nullable()
        .optional()
        .describe(
          "In the CLI, replace the pictures of an ask opened with dispatch ask with local PNG, JPEG, GIF or WebP files, in order, each up to 25 MiB. " +
            "The command checks the bytes, not the extension, and uploads the files to the ask's issue or project. " +
            "Use --clear-images (null) to remove the pictures, or omit both flags to keep them. It can be the only change in the edit. For an ask block, edit the document. " +
            "An older Dispatch server cannot check a picture change before the upload, so with one the command refuses --image and --clear-images, uploads nothing and changes nothing: retry after the server update. " +
            "A refused edit does not undo the uploads. The error names each picture version that was stored."
        ),
      options: z
        .array(
          z.object({
            label: z.string().describe("Selectable option label."),
            description: z.string().optional().describe("Consequence of choosing this option."),
          }),
          { max: DISPATCH_ASK_OPTIONS_MAX }
        )
        .optional()
        .describe(
          `Replace the options with up to ${DISPATCH_ASK_OPTIONS_MAX} options. ${ASK_OPTIONS_CONTRACT} For a document's ask block, use labels without ": ", even in JSON.`
        ),
      multiple: z.boolean().describe("Whether multiple choices may be selected.").optional(),
      urgency: z.enum(ASK_URGENCIES).describe("Replacement decision urgency.").optional(),
      delete_count: deleteCountArgument(z),
    }),
    validation: {
      check: (value) => {
        const input = value as {
          readonly question?: unknown;
          readonly ref?: unknown;
          readonly images?: unknown;
          readonly options?: unknown;
          readonly multiple?: unknown;
          readonly urgency?: unknown;
        };
        return (
          typeof input.question === "string" ||
          typeof input.ref === "string" ||
          input.ref === null ||
          Array.isArray(input.images) ||
          input.images === null ||
          Array.isArray(input.options) ||
          typeof input.multiple === "boolean" ||
          typeof input.urgency === "string"
        );
      },
      message: "Ask edit requires at least one field besides ask.",
    },
  } as const satisfies DispatchToolSpec;
}
