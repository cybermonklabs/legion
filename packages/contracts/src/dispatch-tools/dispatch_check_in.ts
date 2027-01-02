import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export function dispatch_check_in() {
  return {
    name: "dispatch_check_in",
    order: 1510,
    example: { issue: "DSP-1" },
    description:
      "Report at the check-in of an issue. " +
      "Without --form, the command prints what the report must say and writes an empty form to a new file. " +
      "The form has a line for each field and a line for each task under way, with the task filled in. " +
      "Write after each colon, then send the file with --form-file <path>. " +
      "The command ignores lines that start with #, and the file keeps the '# Check-in for' and '# Due at:' lines of the form it was written from: " +
      "a report answers the one reminder its form was made for, and a file of another issue or due time, or of none, is refused. " +
      "Dispatch writes the report as a reply in the check-in's thread. " +
      "Only the session that the check-in names can send it, and only one report for each due time. " +
      "To change a report, edit its comment. " +
      "On 400 INVALID_INPUT Dispatch writes nothing, and the command prints what is missing. " +
      "After a report, the command prints the advice that Dispatch gives. The report stays as you sent it.",
    nearest: {
      name: "dispatch_comment",
      why: "a comment carries free text, and a check-in report carries the fields of the check-in's form, answers the one reminder its form was made for, and only the session the check-in names may send it",
    },
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      form: z
        .string()
        .describe(
          "The filled form. Give --form-file <path> for the file that the command wrote, or - for stdin."
        )
        .optional(),
    }),
  } as const satisfies DispatchToolSpec;
}
