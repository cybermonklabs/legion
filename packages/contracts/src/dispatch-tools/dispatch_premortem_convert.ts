import { BLOCK_INDEX_OWED_RULE, type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export const dispatch_premortem_convert = {
  name: "dispatch_premortem_convert",
  order: 7500,
  example: {
    issue: "DSP-1",
    artifact: "premortem-md",
    prevented_by: [
      {
        risk: 0,
        checks: ["dispatch://DSP-1/artifact/verification-md#b-k1"],
        reason: "k1 fails a slice that ships nothing a user sees.",
      },
      { risk: 1, checks: [], reason: "No check covers a second indexer yet." },
    ],
    preview: true,
  },
  description:
    "Convert a pre-mortem document of an issue into nodes, once, in one transaction. It first " +
    "retires the document: it leaves the issue's document list and takes no new text, its " +
    "address answers the lens the conversion then writes, and each prevented_by at a check " +
    "it holds is removed, since nobody runs its checks. Then it writes one lens of kind " +
    "pre-mortem under the issue, whose verdict is the document's verdict followed by its two " +
    'closing sections, "What a world-class implementation looks like" and "The smallest ' +
    'first slice that proves the model", word for word, and under it one risk for risk 0 ' +
    "and each numbered risk, each with its heading, its early warning and its prevention, " +
    "and a prevented_by pointer to each check its entry names. " +
    "prevented_by holds one entry for each risk the document holds: its number as the " +
    "document numbers it, the dispatch:// addresses of the check blocks that prevent it, of " +
    "any issue of the issue's project ([] for none), and why. An entry for a number the " +
    "document does not hold, a number twice, a risk with no entry, an address that names no " +
    "check block you may see, a blank reason, and an entry of any other shape are refused " +
    "with 400 ARTIFACT_INPUT, naming the entry by its position from 1 and its risk number, " +
    "and an entry naming a check of another project, of a retired document or of the document " +
    "itself, which the conversion retires, with 400 INVALID_POINTER, naming the entry, its " +
    "risk and the check, with preview as without it; nothing is written and the document " +
    "stays unretired. For check addresses in the map, this document-block rule takes precedence: " +
    `${BLOCK_INDEX_OWED_RULE}. A map entry whose block lookup returns BLOCK_INDEX_OWED wraps that refusal, ` +
    "naming the entry, its risk, the document and owed version, with preview as without it. " +
    "A decision or reading that resolves is no check, so its entry remains 400 ARTIFACT_INPUT. " +
    "preview answers what the conversion would write and writes nothing; run it first. " +
    "A document converted already is answered as such, naming its lens, and " +
    "nothing is written. The result names the lens's dispatch://lens/<uuid> address and each " +
    "risk's dispatch://risk/<uuid> address. The conversion appends one event, the document's " +
    "document.retired, whose reason names the lens; a refused call stores nothing. " +
    ISSUE_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    artifact: z
      .string({ min: 1 })
      .describe("The slug of the issue's pre-mortem document, such as graph-premortem-md."),
    prevented_by: z
      .array(
        z.object({
          risk: z
            .number({ int: true, min: 0 })
            .describe("The risk's number as the document numbers it: 0 for risk 0."),
          checks: z
            .array(z.string({ min: 1 }))
            .describe(
              "The dispatch:// addresses of the check blocks that prevent the risk, such as dispatch://KEY-1/artifact/verification-md#b-<id>; [] for none."
            ),
          reason: z
            .string({ min: 1 })
            .describe("Why those checks prevent the risk, or why none does."),
        }),
        { min: 1 }
      )
      .describe("One entry { risk, checks, reason } for each risk the document holds."),
    preview: z
      .boolean()
      .describe("true answers what the conversion would write and writes nothing.")
      .optional(),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
