/**
 * Every fault of R1 and the rows that prove it answered, as data: the 244 numbered faults of the
 * record's part 8 (version 2), copied entry for entry and in order from plan v21 of
 * dispatch://INFRA-6935, section "Every fault of R1 and its row". The words are the plan's own.
 * This list changes only with a new version of the record or of the content, and then the plan
 * changes first.
 *
 * Each entry holds its width, its number at that width, the plan's words for the fault, its
 * content lines (content v12 sections 15.1 to 15.6; empty where the plan writes "—"), and either
 * the titles of the rows that prove it answered (`rows`) or the plan's reason no layout of this
 * part can fix it (`reason`). The row "every fault of R1 has its row" reads this file. That row
 * needs no browser, so it stands in `e2e/__tests__/threads-faults.test.ts`, not among the browser
 * rows of `threads-design.e2e.ts`. It fails for an entry with neither, for a row title no test of
 * the suite has, for a count at a width other than `R1_FAULT_COUNTS`, and for a total other than
 * `R1_FAULT_TOTAL`.
 */

/** R1's widths, in the record's order. */
export const R1_WIDTHS = [390, 1024, 1146, 1440, 2560, 3840] as const;
export type R1Width = (typeof R1_WIDTHS)[number];

/** The record's count of faults at each width (part 8, version 2). */
export const R1_FAULT_COUNTS: Readonly<Record<R1Width, number>> = {
  390: 41,
  1024: 40,
  1146: 42,
  1440: 43,
  2560: 40,
  3840: 38,
};

/** The record's count of faults at every width together. */
export const R1_FAULT_TOTAL = 244;

/** Every distinct row title the list names, in the order the list first names it. */
export const FAULT_ROW_TITLES = [
  "c-built: New thread chooses an agent and sends to it",
  "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
  "c-built: the list's search narrows the list to the threads whose words hold it",
  "c-built: the list's sort reorders the list",
  "c-built: the list's filter narrows the list",
  "the design: the phone (PH-1 to PH-10) @phone",
  "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
  "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
  "the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)",
  "every view of the layouts is drawn at its six widths with nothing off the design's scale",
  "every kind of thread R37 names draws its frame, its kind word and its box",
  "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
  "the design: one box, its send at the right end of its line (BOX-1 to BOX-15)",
  "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
  "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
  "the design: the empty, loading and failed states (ST-1 to ST-15)",
] as const;
export type FaultRowTitle = (typeof FAULT_ROW_TITLES)[number];

interface FaultOfR1 {
  readonly width: R1Width;
  readonly number: number;
  readonly words: string;
  readonly contentLines: readonly string[];
}

/** One fault: the rows that prove it answered, or the reason no layout of this part can fix it. */
export type R1Fault = FaultOfR1 &
  (
    | { readonly rows: readonly FaultRowTitle[]; readonly reason?: never }
    | { readonly reason: string; readonly rows?: never }
  );

/** The 244 faults, in the plan's order: by width, then by number. */
export const R1_FAULTS: readonly R1Fault[] = [
  {
    width: 390,
    number: 1,
    words: "New thread chooses no agent; its options centred",
    contentLines: ["NEW-4", "NEW-15", "NEW-17"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 390,
    number: 2,
    words: "no search, no sort, no filter (his 2026-12-01 01:25Z words)",
    contentLines: ["SF-1", "SF-11", "PH-2"],
    rows: [
      "c-built: the list's search narrows the list to the threads whose words hold it",
      "c-built: the list's sort reorders the list",
      "c-built: the list's filter narrows the list",
      "the design: the phone (PH-1 to PH-10) @phone",
    ],
  },
  {
    width: 390,
    number: 3,
    words: "no order control",
    contentLines: ["REC-7", "U3"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 390,
    number: 4,
    words: 'a list that grows only by "Show the next 20", so he scrolls forever (his 22:57Z words)',
    contentLines: ["PG-1", "PG-2", "PG-5", "PG-7"],
    rows: ["the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)"],
  },
  {
    width: 390,
    number: 5,
    words: "44 px controls",
    contentLines: ["U8", "PH-7"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
      "the design: the phone (PH-1 to PH-10) @phone",
    ],
  },
  {
    width: 390,
    number: 6,
    words: "the top third of the screen before the first row",
    contentLines: ["PH-2"],
    rows: ["the design: the phone (PH-1 to PH-10) @phone"],
  },
  {
    width: 390,
    number: 7,
    words: "every reply open; pages of 5,123 px (INFRA-1098's 4 entries) and 6,945 px",
    contentLines: ["U3", "REC-8", "PH-6", "REC-19", "REC-6"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "the design: the phone (PH-1 to PH-10) @phone",
    ],
  },
  {
    width: 390,
    number: 8,
    words: "the open ask's source line under the question, broken over two lines",
    contentLines: ["REC-4", "ASK-3"],
    rows: [
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 390,
    number: 9,
    words: 'every ask headed "Question"; no state on a row',
    contentLines: ["ROW-1", "ROW-2", "ASK-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 390,
    number: 10,
    words: "no resolved mark",
    contentLines: ["POST-5"],
    rows: ["every kind of thread R37 names draws its frame, its kind word and its box"],
  },
  {
    width: 390,
    number: 11,
    words: "two reply boxes; Send off the content edge, or under the field at the left",
    contentLines: ["BOX-1", "BOX-7"],
    rows: ["the design: one box, its send at the right end of its line (BOX-1 to BOX-15)"],
  },
  {
    width: 390,
    number: 12,
    words: "the page scrolls sideways",
    contentLines: ["U6", "PH-8"],
    rows: [
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
      "the design: the phone (PH-1 to PH-10) @phone",
    ],
  },
  {
    width: 390,
    number: 13,
    words: "New thread is the list's last element",
    contentLines: ["NEW-1"],
    rows: ["the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)"],
  },
  {
    width: 390,
    number: 14,
    words: "New thread chooses no agent; its options centred",
    contentLines: ["NEW-4", "NEW-15", "NEW-17"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 390,
    number: 15,
    words: "two reply boxes; Send off the content edge, or under the field at the left",
    contentLines: ["BOX-1", "BOX-7"],
    rows: ["the design: one box, its send at the right end of its line (BOX-1 to BOX-15)"],
  },
  {
    width: 390,
    number: 16,
    words: "Reply on a line of its own",
    contentLines: ["REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 390,
    number: 17,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 18,
    words: '"Back to the list" out of view',
    contentLines: ["REC-18", "PH-4"],
    rows: [
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "the design: the phone (PH-1 to PH-10) @phone",
    ],
  },
  {
    width: 390,
    number: 19,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 20,
    words:
      "the selected choice a black fill; the caret's box, the chosen option and the unread mark off the blue",
    contentLines: ["CH-9"],
    rows: [
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 21,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 22,
    words:
      'control styles: "All" a circle among pills; outlined buttons with no primary beside them',
    contentLines: ["CH-9"],
    rows: [
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 23,
    words: "Reply and Edit as 12 px underlined words",
    contentLines: ["U8", "REC-9"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 390,
    number: 24,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 25,
    words: "the issue as grey meta at the end of the source line",
    contentLines: ["U1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 390,
    number: 26,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 27,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 28,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 29,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 30,
    words: 'a cut "Replying to" line',
    contentLines: ["BOX-4", "U5"],
    rows: [
      "the design: one box, its send at the right end of its line (BOX-1 to BOX-15)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 390,
    number: 31,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 32,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 33,
    words: "the 17 px indent; names and times not lined up",
    contentLines: ["REC-10", "REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 390,
    number: 34,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 35,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 36,
    words: "colours, filled badges, borders, edges, sizes, weights, icons and gaps",
    contentLines: ["CR-2", "CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 390,
    number: 37,
    words: "no kind mark",
    contentLines: ["ROW-1", "REC-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 390,
    number: 38,
    words: "no avatar; mixed names",
    contentLines: ["U1", "ROW-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 390,
    number: 39,
    words: "issue and pull-request references without their marks; a raw address over three lines",
    contentLines: ["U9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 390,
    number: 40,
    words: "the time and the mark move with the kind word",
    contentLines: ["ROW-4", "ROW-5"],
    rows: ["the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)"],
  },
  {
    width: 390,
    number: 41,
    words: "(copy)",
    contentLines: [],
    reason: "the copy's (record 1.4): no layout can fix it",
  },
  {
    width: 1024,
    number: 1,
    words: "too narrow: the record 548 px, the question about 160 px beside its source line",
    contentLines: ["LS-4", "REC-4", "ASK-3"],
    rows: [
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 1024,
    number: 2,
    words: "New thread chooses no agent; its options centred",
    contentLines: ["NEW-4", "NEW-15"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 1024,
    number: 3,
    words: "pictures drawn small",
    contentLines: ["REC-6", "REC-19"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1024,
    number: 4,
    words: "no search, no sort, no filter",
    contentLines: ["SF-1", "SF-11"],
    rows: [
      "c-built: the list's search narrows the list to the threads whose words hold it",
      "c-built: the list's sort reorders the list",
      "c-built: the list's filter narrows the list",
    ],
  },
  {
    width: 1024,
    number: 5,
    words: "no order control",
    contentLines: ["REC-7", "U3"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1024,
    number: 6,
    words: "a list that only grows, so he scrolls forever",
    contentLines: ["PG-1", "PG-2", "PG-5", "PG-7"],
    rows: ["the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)"],
  },
  {
    width: 1024,
    number: 7,
    words: "two columns whose contents differ in kind and size",
    contentLines: ["PH-1"],
    rows: [
      "the design: the phone (PH-1 to PH-10) @phone",
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
    ],
  },
  {
    width: 1024,
    number: 8,
    words: "44 px controls",
    contentLines: ["U8"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 9,
    words: "the header pile",
    contentLines: [],
    reason:
      "the page's header, above Threads (INFRA-6758's branch at 242d7fd6): no layout of this part can fix it",
  },
  {
    width: 1024,
    number: 10,
    words: "too narrow: the record 548 px, the question about 160 px beside its source line",
    contentLines: ["LS-4", "REC-4", "ASK-3"],
    rows: [
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 1024,
    number: 11,
    words: "every reply open; INFRA-1098's 4,999 px page",
    contentLines: ["U3", "REC-8", "REC-19", "REC-6", "PH-1"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "the design: the phone (PH-1 to PH-10) @phone",
    ],
  },
  {
    width: 1024,
    number: 12,
    words:
      "the page scrolls as a whole; opening a thread takes the view row and its count off the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1024,
    number: 13,
    words: "23 names on six lines; two authors read as one",
    contentLines: ["ROW-8", "U1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1024,
    number: 14,
    words: "no resolved mark",
    contentLines: ["POST-5"],
    rows: ["every kind of thread R37 names draws its frame, its kind word and its box"],
  },
  {
    width: 1024,
    number: 15,
    words: 'every ask headed "Question"; no state on a row',
    contentLines: ["ROW-1", "ROW-2", "ASK-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 1024,
    number: 16,
    words: "two reply boxes",
    contentLines: ["BOX-1"],
    rows: ["the design: one box, its send at the right end of its line (BOX-1 to BOX-15)"],
  },
  {
    width: 1024,
    number: 17,
    words: "New thread is the list's last element, while the empty main column says to use it",
    contentLines: ["NEW-1"],
    rows: ["the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)"],
  },
  {
    width: 1024,
    number: 18,
    words:
      "the page scrolls as a whole; opening a thread takes the view row and its count off the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1024,
    number: 19,
    words: "New thread chooses no agent; its options centred",
    contentLines: ["NEW-4", "NEW-15"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 1024,
    number: 20,
    words: "Reply on a line of its own",
    contentLines: ["REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1024,
    number: 21,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 22,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 23,
    words: "the opened record's row unmarked, and the look of the selected choice",
    contentLines: ["ROW-13", "CH-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 24,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 25,
    words:
      'control styles: "All" a circle among pills; outlined buttons with no primary beside them',
    contentLines: ["CH-9"],
    rows: [
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 26,
    words: "Reply and Edit as 12 px underlined words",
    contentLines: ["U8", "REC-9"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1024,
    number: 27,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 28,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 29,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 30,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 31,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 32,
    words: "the 23 px indent; names and times not lined up",
    contentLines: ["REC-10", "REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1024,
    number: 33,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 34,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 35,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1024,
    number: 36,
    words: "no kind mark",
    contentLines: ["ROW-1", "REC-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1024,
    number: 37,
    words: 'no avatar; mixed names; "⏱ CI" and "🏗 CI"',
    contentLines: ["U1", "ROW-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1024,
    number: 38,
    words: "references without their marks",
    contentLines: ["U9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1024,
    number: 39,
    words: "the time and the mark move with the kind word",
    contentLines: ["ROW-4", "ROW-5"],
    rows: ["the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)"],
  },
  {
    width: 1024,
    number: 40,
    words: "(copy)",
    contentLines: [],
    reason: "the copy's (record 1.4): no layout can fix it",
  },
  {
    width: 1146,
    number: 1,
    words: "the 1000 px strip, 17 px in from the header's edge",
    contentLines: [],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1146,
    number: 2,
    words: "New thread chooses no agent; its options centred",
    contentLines: ["NEW-4", "NEW-15"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 1146,
    number: 3,
    words: "the 1000 px strip, 17 px in from the header's edge",
    contentLines: [],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1146,
    number: 4,
    words: "pictures drawn in 636 px",
    contentLines: ["REC-6", "REC-19"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1146,
    number: 5,
    words: "no search, no sort, no filter",
    contentLines: ["SF-1", "SF-11"],
    rows: [
      "c-built: the list's search narrows the list to the threads whose words hold it",
      "c-built: the list's sort reorders the list",
      "c-built: the list's filter narrows the list",
    ],
  },
  {
    width: 1146,
    number: 6,
    words: "no order control",
    contentLines: ["REC-7", "U3"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1146,
    number: 7,
    words: "a list that only grows, so he scrolls forever",
    contentLines: ["PG-1", "PG-2", "PG-5", "PG-7"],
    rows: ["the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)"],
  },
  {
    width: 1146,
    number: 8,
    words: "two columns whose contents differ in kind and size",
    contentLines: ["PH-1"],
    rows: [
      "the design: the phone (PH-1 to PH-10) @phone",
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
    ],
  },
  {
    width: 1146,
    number: 9,
    words: "44 px controls",
    contentLines: ["U8"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 10,
    words: "the header pile",
    contentLines: [],
    reason:
      "the page's header, above Threads (INFRA-6758's branch at 242d7fd6): no layout of this part can fix it",
  },
  {
    width: 1146,
    number: 11,
    words: "the side source line",
    contentLines: ["REC-4", "ASK-3"],
    rows: [
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 1146,
    number: 12,
    words: "every reply open; INFRA-1098's 5,127 px page",
    contentLines: ["U3", "REC-8", "REC-19", "REC-6", "PH-1"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "the design: the phone (PH-1 to PH-10) @phone",
    ],
  },
  {
    width: 1146,
    number: 13,
    words: "the page scrolls as a whole; the view row leaves the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1146,
    number: 14,
    words: "a code block runs sideways, its line cut",
    contentLines: ["U6"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1146,
    number: 15,
    words: "23 names on six lines",
    contentLines: ["ROW-8", "U1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1146,
    number: 16,
    words: "no resolved mark",
    contentLines: ["POST-5"],
    rows: ["every kind of thread R37 names draws its frame, its kind word and its box"],
  },
  {
    width: 1146,
    number: 17,
    words: 'every ask headed "Question"; no state on a row',
    contentLines: ["ROW-1", "ROW-2", "ASK-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 1146,
    number: 18,
    words: "two reply boxes",
    contentLines: ["BOX-1"],
    rows: ["the design: one box, its send at the right end of its line (BOX-1 to BOX-15)"],
  },
  {
    width: 1146,
    number: 19,
    words: "New thread is the list's last element",
    contentLines: ["NEW-1"],
    rows: ["the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)"],
  },
  {
    width: 1146,
    number: 20,
    words: "the page scrolls as a whole; the view row leaves the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1146,
    number: 21,
    words: "New thread chooses no agent; its options centred",
    contentLines: ["NEW-4", "NEW-15"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 1146,
    number: 22,
    words: "replies 100 px apart",
    contentLines: ["REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1146,
    number: 23,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 24,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 25,
    words: "the opened record's row unmarked",
    contentLines: ["ROW-13", "CH-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 26,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 27,
    words:
      'control styles: "All" a circle among pills; outlined buttons with no primary beside them',
    contentLines: ["CH-9"],
    rows: [
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 28,
    words: "Reply and Edit as 12 px underlined words",
    contentLines: ["U8", "REC-9"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1146,
    number: 29,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 30,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 31,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 32,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 33,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 34,
    words: "the 23 px indent; names and times not lined up",
    contentLines: ["REC-10", "REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1146,
    number: 35,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 36,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 37,
    words: "colours, filled badges, sizes, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1146,
    number: 38,
    words: "no kind mark",
    contentLines: ["ROW-1", "REC-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1146,
    number: 39,
    words: "no avatar; mixed names; one agent with two names",
    contentLines: ["U1", "ROW-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1146,
    number: 40,
    words: "references without their marks; a raw address over three lines",
    contentLines: ["U9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1146,
    number: 41,
    words: "the time and the mark move with the kind word",
    contentLines: ["ROW-4", "ROW-5"],
    rows: ["the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)"],
  },
  {
    width: 1146,
    number: 42,
    words: "(copy)",
    contentLines: [],
    reason: "the copy's (record 1.4): no layout can fix it",
  },
  {
    width: 1440,
    number: 1,
    words:
      "the 1000 px strip, 164 px blank each side; the 340 px list wraps a first line after about 44 characters",
    contentLines: ["LS-4", "ROW-6"],
    rows: [
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
    ],
  },
  {
    width: 1440,
    number: 2,
    words:
      "New thread chooses no agent; `last_seen` in each detail; three left edges in the chooser",
    contentLines: ["NEW-4", "NEW-15", "NEW-9"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 1440,
    number: 3,
    words:
      "the 1000 px strip, 164 px blank each side; the 340 px list wraps a first line after about 44 characters",
    contentLines: ["LS-4", "ROW-6"],
    rows: [
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
    ],
  },
  {
    width: 1440,
    number: 4,
    words: "pictures drawn in 636 px",
    contentLines: ["REC-6", "REC-19"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1440,
    number: 5,
    words: "INFRA-202's 3,542-character root a 636 px block",
    contentLines: ["REC-6", "ROW-6"],
    rows: [
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
    ],
  },
  {
    width: 1440,
    number: 6,
    words: "no search, no sort, no filter",
    contentLines: ["SF-1", "SF-11"],
    rows: [
      "c-built: the list's search narrows the list to the threads whose words hold it",
      "c-built: the list's sort reorders the list",
      "c-built: the list's filter narrows the list",
    ],
  },
  {
    width: 1440,
    number: 7,
    words: "no order control",
    contentLines: ["REC-7", "U3"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1440,
    number: 8,
    words: "a list that only grows, so he scrolls forever",
    contentLines: ["PG-1", "PG-2", "PG-5", "PG-7"],
    rows: ["the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)"],
  },
  {
    width: 1440,
    number: 9,
    words: "two columns whose contents differ in kind and size",
    contentLines: ["PH-1"],
    rows: [
      "the design: the phone (PH-1 to PH-10) @phone",
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
    ],
  },
  {
    width: 1440,
    number: 10,
    words: "seven control heights, a 24 px Send among them",
    contentLines: ["U8", "BOX-7"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
      "the design: one box, its send at the right end of its line (BOX-1 to BOX-15)",
    ],
  },
  {
    width: 1440,
    number: 11,
    words: "the side source line",
    contentLines: ["REC-4", "ASK-3"],
    rows: [
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 1440,
    number: 12,
    words: "one ask in several looks; option words 31 to 37 px inside their box",
    contentLines: ["ASK-2", "CR-2", "CR-3"],
    rows: ["every kind of thread R37 names draws its frame, its kind word and its box"],
  },
  {
    width: 1440,
    number: 13,
    words: "two reply boxes",
    contentLines: ["BOX-1"],
    rows: ["the design: one box, its send at the right end of its line (BOX-1 to BOX-15)"],
  },
  {
    width: 1440,
    number: 14,
    words:
      "every reply open; the box after 857 replies; INFRA-1098's 4,936 px page; the owner's nine-paragraph post fills the first screen",
    contentLines: ["U3", "U4", "REC-8", "REC-19", "REC-6", "PH-1", "REC-6"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "the design: one box, its send at the right end of its line (BOX-1 to BOX-15)",
      "the design: the phone (PH-1 to PH-10) @phone",
    ],
  },
  {
    width: 1440,
    number: 15,
    words:
      "the page scrolls as a whole; one column blank at the other's end; the view row leaves the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1440,
    number: 16,
    words: 'every ask headed "Question"; no state on a row',
    contentLines: ["ROW-1", "ROW-2", "ASK-1", "ASK-12"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 1440,
    number: 17,
    words: "no resolved mark; a quote names no document",
    contentLines: ["POST-5", "ROW-7", "TEXT-3"],
    rows: [
      "every kind of thread R37 names draws its frame, its kind word and its box",
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
    ],
  },
  {
    width: 1440,
    number: 18,
    words: "23 names on six lines",
    contentLines: ["ROW-8", "U1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1440,
    number: 19,
    words: "a code block runs sideways",
    contentLines: ["U6"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1440,
    number: 20,
    words: "New thread is the list's last element",
    contentLines: ["NEW-1"],
    rows: ["the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)"],
  },
  {
    width: 1440,
    number: 21,
    words:
      "the page scrolls as a whole; one column blank at the other's end; the view row leaves the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 1440,
    number: 22,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 23,
    words: "the view row's uneven gaps",
    contentLines: [],
    reason:
      "the page's view row, above Threads (INFRA-1196's page, INFRA-6758's branch): no layout of this part can fix it",
  },
  {
    width: 1440,
    number: 24,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 25,
    words:
      "the opened record's row unmarked; a record opened by its address leaves its row off the screen",
    contentLines: ["ROW-13", "PG-7", "CH-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)",
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 26,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 27,
    words:
      'control styles: "All" a circle among pills; outlined buttons with no primary beside them',
    contentLines: ["CH-9"],
    rows: [
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 28,
    words: "Reply and Edit as 12 px underlined words",
    contentLines: ["U8", "REC-9"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1440,
    number: 29,
    words: "sizes and weights; the retraction's reason as 12 px meta",
    contentLines: ["ASK-10", "CR-7"],
    rows: [
      "every kind of thread R37 names draws its frame, its kind word and its box",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 30,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 31,
    words: "a first line cut inside an address; INFRA-203's rows cut to the same words",
    contentLines: ["U5", "ROW-6", "U5"],
    rows: [
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
    ],
  },
  {
    width: 1440,
    number: 32,
    words:
      "New thread chooses no agent; `last_seen` in each detail; three left edges in the chooser",
    contentLines: ["NEW-4", "NEW-15", "NEW-9"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 1440,
    number: 33,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 34,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 35,
    words: "the 23 px indent; names and times not lined up",
    contentLines: ["REC-10", "REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1440,
    number: 36,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 37,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-4"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 1440,
    number: 38,
    words: "one ask in several looks; option words 31 to 37 px inside their box",
    contentLines: ["ASK-2", "CR-2", "CR-3"],
    rows: ["every kind of thread R37 names draws its frame, its kind word and its box"],
  },
  {
    width: 1440,
    number: 39,
    words: "no kind mark",
    contentLines: ["ROW-1", "REC-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1440,
    number: 40,
    words: "no avatar; mixed names; one agent with two names",
    contentLines: ["U1", "ROW-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 1440,
    number: 41,
    words: "references without their marks",
    contentLines: ["U9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 1440,
    number: 42,
    words: "the time and the mark move with the kind word",
    contentLines: ["ROW-4", "ROW-5"],
    rows: ["the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)"],
  },
  {
    width: 1440,
    number: 43,
    words: "(copy)",
    contentLines: [],
    reason: "the copy's (record 1.4): no layout can fix it",
  },
  {
    width: 2560,
    number: 1,
    words: "the 1000 px strip, 724 px blank each side, starting at 808 px",
    contentLines: [],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 2560,
    number: 2,
    words: "New thread, a 636 px strip that chooses no agent",
    contentLines: ["NEW-4", "NEW-15"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 2560,
    number: 3,
    words: "the 1000 px strip, 724 px blank each side, starting at 808 px",
    contentLines: [],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 2560,
    number: 4,
    words: "pictures drawn in 636 px",
    contentLines: ["REC-6", "REC-19"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 2560,
    number: 5,
    words: "no search, no sort, no filter",
    contentLines: ["SF-1", "SF-11"],
    rows: [
      "c-built: the list's search narrows the list to the threads whose words hold it",
      "c-built: the list's sort reorders the list",
      "c-built: the list's filter narrows the list",
    ],
  },
  {
    width: 2560,
    number: 6,
    words: "no order control",
    contentLines: ["REC-7", "U3"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 2560,
    number: 7,
    words: "a list that only grows, so he scrolls forever",
    contentLines: ["PG-1", "PG-2", "PG-5", "PG-7"],
    rows: ["the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)"],
  },
  {
    width: 2560,
    number: 8,
    words: "two columns whose contents differ in kind and size",
    contentLines: ["ST-6", "LS-9"],
    rows: [
      "the design: the empty, loading and failed states (ST-1 to ST-15)",
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
    ],
  },
  {
    width: 2560,
    number: 9,
    words: "seven control heights",
    contentLines: ["U8"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 10,
    words: "the side source line",
    contentLines: ["REC-4", "ASK-3"],
    rows: [
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 2560,
    number: 11,
    words: "one ask in several looks",
    contentLines: ["ASK-2"],
    rows: ["every kind of thread R37 names draws its frame, its kind word and its box"],
  },
  {
    width: 2560,
    number: 12,
    words: "two reply boxes",
    contentLines: ["BOX-1"],
    rows: ["the design: one box, its send at the right end of its line (BOX-1 to BOX-15)"],
  },
  {
    width: 2560,
    number: 13,
    words: "every reply open; INFRA-1098's 4,936 px page",
    contentLines: ["U3", "REC-8", "REC-19", "REC-6", "LS-4"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
    ],
  },
  {
    width: 2560,
    number: 14,
    words: "the page scrolls as a whole; the view row leaves the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 2560,
    number: 15,
    words: "no resolved mark",
    contentLines: ["POST-5"],
    rows: ["every kind of thread R37 names draws its frame, its kind word and its box"],
  },
  {
    width: 2560,
    number: 16,
    words: 'every ask headed "Question"; no state on a row',
    contentLines: ["ROW-1", "ROW-2", "ASK-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 2560,
    number: 17,
    words: "a code block runs sideways",
    contentLines: ["U6"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 2560,
    number: 18,
    words: "23 names on six lines",
    contentLines: ["ROW-8", "U1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 2560,
    number: 19,
    words: "New thread is the list's last element",
    contentLines: ["NEW-1"],
    rows: ["the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)"],
  },
  {
    width: 2560,
    number: 20,
    words: "the page scrolls as a whole; the view row leaves the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 2560,
    number: 21,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 22,
    words: "the view row's uneven gaps",
    contentLines: [],
    reason:
      "the page's view row, above Threads (INFRA-1196's page, INFRA-6758's branch): no layout of this part can fix it",
  },
  {
    width: 2560,
    number: 23,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 24,
    words: "the opened record's row unmarked",
    contentLines: ["ROW-13", "CH-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 25,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 26,
    words:
      'control styles: "All" a circle among pills; "Decline to answer" outlined alone; "Asked of" filled at rest',
    contentLines: ["CH-9", "CR-6", "CR-8"],
    rows: [
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 27,
    words: "Reply and Edit as 12 px underlined words",
    contentLines: ["U8", "REC-9"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 2560,
    number: 28,
    words: "sizes and weights; INFRA-1098's whole question set heavier",
    contentLines: ["CR-2"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 29,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 30,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 31,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 32,
    words: "the 23 px indent; names and times not lined up",
    contentLines: ["REC-10", "REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 2560,
    number: 33,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 34,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 35,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: [],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 2560,
    number: 36,
    words: "no kind mark",
    contentLines: ["ROW-1", "REC-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 2560,
    number: 37,
    words: "no avatar; mixed names",
    contentLines: ["U1", "ROW-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 2560,
    number: 38,
    words: "references without their marks; a raw address broken over lines",
    contentLines: ["U9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 2560,
    number: 39,
    words: "the time and the mark move with the kind word",
    contentLines: ["ROW-4", "ROW-5"],
    rows: ["the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)"],
  },
  {
    width: 2560,
    number: 40,
    words: "(copy)",
    contentLines: [],
    reason: "the copy's (record 1.4): no layout can fix it",
  },
  {
    width: 3840,
    number: 1,
    words: "the 1000 px strip, 1,364 px blank each side, starting at 1,448 px",
    contentLines: [],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 3840,
    number: 2,
    words: "New thread, a 636 px strip at the window's centre that chooses no agent",
    contentLines: ["NEW-4", "NEW-15"],
    rows: [
      "c-built: New thread chooses an agent and sends to it",
      "the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)",
    ],
  },
  {
    width: 3840,
    number: 3,
    words: "the 1000 px strip, 1,364 px blank each side, starting at 1,448 px",
    contentLines: [],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 3840,
    number: 4,
    words: "pictures drawn in 636 px, the owner's own among them",
    contentLines: ["REC-6", "REC-19"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 3840,
    number: 5,
    words: "no search, no sort, no filter",
    contentLines: ["SF-1", "SF-11"],
    rows: [
      "c-built: the list's search narrows the list to the threads whose words hold it",
      "c-built: the list's sort reorders the list",
      "c-built: the list's filter narrows the list",
    ],
  },
  {
    width: 3840,
    number: 6,
    words: "no order control",
    contentLines: ["REC-7", "U3"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 3840,
    number: 7,
    words: "a list that only grows, so he scrolls forever",
    contentLines: ["PG-1", "PG-2", "PG-5", "PG-7"],
    rows: ["the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)"],
  },
  {
    width: 3840,
    number: 8,
    words: "two columns whose contents differ in kind and size",
    contentLines: ["ST-6", "LS-9"],
    rows: [
      "the design: the empty, loading and failed states (ST-1 to ST-15)",
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
    ],
  },
  {
    width: 3840,
    number: 9,
    words: "seven control heights",
    contentLines: ["U8"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 10,
    words: "two reply boxes",
    contentLines: ["BOX-1"],
    rows: ["the design: one box, its send at the right end of its line (BOX-1 to BOX-15)"],
  },
  {
    width: 3840,
    number: 11,
    words: "every reply open; INFRA-1098's 4,936 px page",
    contentLines: ["U3", "REC-8", "REC-19", "REC-6", "LS-4"],
    rows: [
      "c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
    ],
  },
  {
    width: 3840,
    number: 12,
    words: "20 rows fill the 2,160 px window; one column blank at the other's end",
    contentLines: ["PG-2", "LS-4"],
    rows: [
      "the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)",
      "c-built: at each width of R1 Threads' column takes the whole width the shell gives it",
    ],
  },
  {
    width: 3840,
    number: 13,
    words: "no resolved mark",
    contentLines: ["POST-5"],
    rows: ["every kind of thread R37 names draws its frame, its kind word and its box"],
  },
  {
    width: 3840,
    number: 14,
    words: 'every ask headed "Question"; no state on a row',
    contentLines: ["ROW-1", "ROW-2", "ASK-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "every kind of thread R37 names draws its frame, its kind word and its box",
    ],
  },
  {
    width: 3840,
    number: 15,
    words: "code blocks run sideways",
    contentLines: ["U6"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 3840,
    number: 16,
    words: "23 names on six lines",
    contentLines: ["ROW-8", "U1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 3840,
    number: 17,
    words: "New thread is the list's last element",
    contentLines: ["NEW-1"],
    rows: ["the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)"],
  },
  {
    width: 3840,
    number: 18,
    words: "the view row leaves the screen",
    contentLines: ["LS-4"],
    rows: ["c-built: at each width of R1 Threads' column takes the whole width the shell gives it"],
  },
  {
    width: 3840,
    number: 19,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-3"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 20,
    words: "the view row's uneven gaps",
    contentLines: [],
    reason:
      "the page's view row, above Threads (INFRA-1196's page, INFRA-6758's branch): no layout of this part can fix it",
  },
  {
    width: 3840,
    number: 21,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-3"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 22,
    words: "the opened record's row unmarked",
    contentLines: ["ROW-13", "CH-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 23,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-3"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 24,
    words:
      'control styles: "All" a circle among pills; outlined buttons with no primary beside them',
    contentLines: ["CH-9"],
    rows: [
      "the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)",
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 25,
    words: "Reply and Edit as 12 px underlined words",
    contentLines: ["U8", "REC-9"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 3840,
    number: 26,
    words: '"Change answer" a bold black underlined word',
    contentLines: ["CR-6"],
    reason:
      "INFRA-6758's card as built at 242d7fd6 (spec v6 non-goal): a request to INFRA-6758 stands",
  },
  {
    width: 3840,
    number: 27,
    words: "sizes and weights; INFRA-1098's whole question set heavier",
    contentLines: ["CR-2"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 28,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-3"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 29,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-3"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 30,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-3"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 31,
    words: "the 23 px indent; names and times not lined up",
    contentLines: ["REC-10", "REC-9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 3840,
    number: 32,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-3"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 33,
    words: "colours, filled badges, icons, gaps and edges",
    contentLines: ["CR-3"],
    rows: [
      "every view of the layouts is drawn at its six widths with nothing off the design's scale",
    ],
  },
  {
    width: 3840,
    number: 34,
    words: "no kind mark",
    contentLines: ["ROW-1", "REC-1"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 3840,
    number: 35,
    words: "no avatar; mixed names",
    contentLines: ["U1", "ROW-9"],
    rows: [
      "the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)",
      "the design: the opened record (REC-1 to REC-19, U2 to U5, U9)",
    ],
  },
  {
    width: 3840,
    number: 36,
    words: "references without their marks",
    contentLines: ["U9"],
    rows: ["the design: the opened record (REC-1 to REC-19, U2 to U5, U9)"],
  },
  {
    width: 3840,
    number: 37,
    words: "the time and the mark move with the kind word",
    contentLines: ["ROW-4", "ROW-5"],
    rows: ["the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)"],
  },
  {
    width: 3840,
    number: 38,
    words: "(copy)",
    contentLines: [],
    reason: "the copy's (record 1.4): no layout can fix it",
  },
];
