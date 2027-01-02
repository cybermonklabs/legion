import type { DispatchToolSpec } from "./shared";

export function dispatch_parent_approve() {
  return {
    name: "dispatch_parent_approve",
    order: 3000,
    example: {
      issue: "DSP-1",
      spec_version: 2,
      verification_version: 3,
      divides: { "read-title": "dispatch://DSP-2/spec#b-read" },
      carries: { "read-check": "dispatch://DSP-2/artifact/verification-md#b-read-check" },
    },
    description:
      "Use this command when you lead a parent issue as its architect and a child's spec or test plan is ready for approval.\n" +
      "Use it only when both issues belong to the same project.\n" +
      "You can approve requirements that only divide work already approved for the parent.\n" +
      "You can approve a test plan that keeps the child's last approved checks at least as strong.\n" +
      "The test plan can add new checks.\n" +
      "It can also change the run of an approved check if the rest of that check stays the same.\n" +
      "Dispatch cannot tell whether a new run makes the check weaker, so compare the two yourself.\n" +
      "A person must approve work outside the parent's approved scope, removal of approved child work, or a weaker check.\n" +
      "A person must also approve additions, edits, or removals of term definitions in the child's spec or Verification.\n\n" +
      "Give the current version of either document or both.\n" +
      "If a requested document is missing, unreadable, or at a different version, Dispatch approves neither document.\n" +
      "Dispatch explains that problem unless the other document needs a person's approval.\n" +
      "If the version has changed, review the current version before you try again.\n" +
      "When Dispatch accepts your approval, it prints the approved versions.\n\n" +
      "If a person must approve one of the versions you give, Dispatch records no new approval for either document.\n" +
      "Dispatch reports the document, its version, and why it needs a person's approval.\n" +
      "If anything but the run of a check changed and Dispatch cannot tell whether the check is still as strong, a person must decide.\n" +
      "If a person requests changes, Dispatch blocks parent approval until a person approves the document.\n" +
      "A parent approval leaves any open request for a person's approval unchanged.\n" +
      "Use dispatch request-approval on the child issue to ask the person to approve that version.\n" +
      "You can request a person's approval even after the parent approves.",
    arguments: (z) => ({
      issue: z.string().describe("The child issue's key, not the parent's."),
      spec_version: z
        .number({ int: true, min: 1 })
        .optional()
        .describe("The current version number of the child's spec you reviewed."),
      verification_version: z
        .number({ int: true, min: 1 })
        .optional()
        .describe(
          "The current version number of the child's test plan, called Verification in Dispatch."
        ),
      divides: z
        .unknown()
        .optional()
        .describe(
          "Give one entry for each requirement added or changed since the child's last approved spec.\n" +
            "If the child has no approved spec, include every requirement.\n" +
            "Use the child requirement's block ID as the key.\n" +
            "Use the link to the approved parent requirement it helps deliver as the value.\n" +
            "Omit this map if no requirements are new or changed.\n" +
            "If you give this map, also give the child's spec version."
        ),
      carries: z
        .unknown()
        .optional()
        .describe(
          "Give one entry for each check you reuse from the parent.\n" +
            "Use the child check's block ID as the key.\n" +
            "Use the link to the approved parent check as the value.\n" +
            "A new check needs no map entry.\n" +
            "Omit this map if you reused no checks from the parent.\n" +
            "If you give this map, also give the child's test plan version."
        ),
    }),
    validation: {
      check(value) {
        const args = value as Readonly<Record<string, unknown>>;
        const validMap = (links: unknown, version: unknown) =>
          links === undefined ||
          (version !== undefined &&
            links !== null &&
            typeof links === "object" &&
            !Array.isArray(links) &&
            Object.values(links).every((link) => typeof link === "string"));
        return (
          (args["spec_version"] !== undefined || args["verification_version"] !== undefined) &&
          validMap(args["divides"], args["spec_version"]) &&
          validMap(args["carries"], args["verification_version"])
        );
      },
      message:
        "Give at least one document version. If you give a JSON map, also give the version of the document it describes.",
    },
  } as const satisfies DispatchToolSpec;
}
