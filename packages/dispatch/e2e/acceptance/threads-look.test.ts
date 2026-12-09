/** What `threads-look-judge.ts` decides: each assertion of the browser look of check c-production
 *  of Threads (dispatch://INFRA-6935, Verification v15), run against stand-in states of what its
 *  runner, `threads-look.ts`, reads of a preview. No row starts a browser or reaches a preview:
 *  each hands the judge plain data, as the runner does after a run, and reads the lines the run
 *  prints. One stand-in holds the design and passes every assertion. Each other one breaks one
 *  thing the design asks for (the bar's order, the chooser's first rows, the rows' places over
 *  the 30 s, the Tab to the message box, the write fence) and fails on the assertion that reads
 *  it, which the run's last line names, with every line before it the design's
 *  (dispatch://INFRA-6935/comment/bcf36ec9-94ee-40df-b33a-28e87ea92854). The data is neutral: an
 *  issue ACME-12 on a preview no row reaches. */

import { expect, test } from "bun:test";

import {
  type ChooserOpenRead,
  type ChooserOption,
  judge,
  type LoggedRequest,
  type LookState,
  type RegistryAnswerRead,
  type WideBarRead,
  type WidthLook,
} from "./threads-look-judge";

/** The preview every stand-in names: a host no row reaches. */
const preview = "http://preview.example:8766";

/** The page the look opens, on the stand-ins' issue. */
const page = "/issues/ACME-12/threads?issue_page=new";

/** One request of a width's log, to the preview. */
function sent(
  method: string,
  path: string,
  answer: LoggedRequest["answers"][number] | null,
  answeredHere = false
): LoggedRequest {
  return {
    answers: answer === null ? [] : [answer],
    answeredHere,
    method,
    url: `${preview}${path}`,
  };
}

/** The development sign-in, the page it redirects to, and the page's sign-in read. */
const signedIn: readonly LoggedRequest[] = [
  sent("GET", `/auth/_dev/signin?login=threads-look&next=${encodeURIComponent(page)}`, {
    status: 302,
  }),
  sent("GET", page, { status: 200 }),
  sent("GET", "/auth/whoami", { status: 200 }),
];

/** The read mark the page sends once the record has stood open a second, which the fence
 *  answered with a 204 so that it never left the browser. */
const readMark = sent("PUT", "/api/v1/me/threads/t-41/read", { status: 204 }, true);

/** What both widths read alike, up to the first row's record. */
const opening = {
  answer: { path: page, signIn: 302, status: 200, url: `${preview}${page}` },
  back: { current: "page" },
  firstRow: {
    age: "2 days ago",
    datetime: "2026-12-04T09:30:00Z",
    firstLine: "Preview sample: one line",
    order: ["t-41", "t-42"],
    kind: "Question",
  },
  whoami: { body: { kind: "user", login: "threads-look" }, status: 200 },
};

/** The bar at 1440: its five parts in their order from the left, above the first row. */
const wideBar: WideBarRead = {
  actions: 1,
  bar: { height: 36, width: 944, x: 24, y: 112 },
  controlRows: 1,
  fill: "rgb(20, 71, 230)",
  firstRow: { height: 64, width: 944, x: 24, y: 156 },
  parts: [
    { count: 1, part: "search", x: 24 },
    { count: 1, part: "switch", x: 336.4 },
    { count: 1, part: "filter", x: 590 },
    { count: 1, part: "view", x: 662 },
    { count: 1, part: "newThread", x: 860 },
  ],
  phoneForms: 0,
};

/** The chooser's options at its open: the issue's own agents first (the planner's role, which the
 *  issue's agents record; the implementer's role, which the claim's holder holds in the registry;
 *  the route's holder's session), then the others. */
const options: readonly ChooserOption[] = [
  { name: "Planner", target: "role:planner-acme-12" },
  { name: "Implementer", target: "role:implementer-acme-12" },
  { name: "Router", target: "session:s-route" },
  { name: "Other agent", target: "session:s-other" },
  { name: "Other tester", target: "role:tester-other-1" },
];

/** New thread's chooser at its open, with the page's own answers that name the issue's agents:
 *  the route's holder, the implementer that holds the claim, and the planner the issue's agents
 *  record by its role, which the registry lists a session for. */
const chooser: ChooserOpenRead = {
  collaborators: {
    agents: [{ legion: { role_token: "planner-acme-12" }, session_id: "s-planner" }],
  },
  issue: { claim: { actor: { id: "s-implementer", kind: "session" } }, route_holder: "s-route" },
  options,
  registry: [
    { roles: ["planner-acme-12"], session_id: "s-planner" },
    { roles: ["implementer-acme-12"], session_id: "s-implementer" },
    { roles: null, session_id: "s-route" },
    { roles: ["tester-other-1"], session_id: "s-other" },
  ],
};

/** The registry's first answer in the 30 s. */
const firstAnswer: RegistryAnswerRead = { at: 12_900, options, status: 200 };

/** The registry's two answers in the 30 s: the second adds two agents after the rows. */
const registryAnswers: readonly RegistryAnswerRead[] = [
  firstAnswer,
  {
    at: 27_940,
    options: [
      ...options,
      { name: "New agent", target: "session:s-new" },
      { name: "Newer agent", target: "session:s-newer" },
    ],
    status: 200,
  },
];

/** The options with the implementer's role and the route's holder in each other's places. */
const swapped: readonly ChooserOption[] = [
  { name: "Planner", target: "role:planner-acme-12" },
  { name: "Router", target: "session:s-route" },
  { name: "Implementer", target: "role:implementer-acme-12" },
  { name: "Other agent", target: "session:s-other" },
  { name: "Other tester", target: "role:tester-other-1" },
];

/** What the look reads at 1440 where the page draws the design. */
const wide: WidthLook = {
  ...opening,
  choice: {
    boxCharacters: 0,
    chosen: "role:planner-acme-12",
    focus: 'textarea "Message"',
    inBox: true,
    listShut: true,
  },
  chooser,
  list: { column: 968, list: 968, record: null, root: 968 },
  record: { column: 968, list: null, record: 968, root: 968 },
  registryAnswers,
  requests: [
    ...signedIn,
    sent("GET", "/api/v1/issues/ACME-12", { status: 200 }),
    sent("GET", "/api/github/rest/repos/acme/widgets/pulls/12", { status: 503 }),
    readMark,
    sent("GET", "/api/v1/agents", { failed: "net::ERR_ABORTED" }),
    sent("GET", "/api/v1/agents", null),
  ],
  sideways: ["the list", "the record", "the list again", "New thread"].map((state) => ({
    clientWidth: 1440,
    innerWidth: 1440,
    scrollWidth: 1440,
    state,
  })),
  sockets: { kept: [], out: ["/ws/live"] },
  tab: { boxCharacters: 0, caret: true, focus: 'textarea "Message"', inBox: true },
  wideBar,
  width: 1440,
};

/** What the look reads at 390 where the page draws the design. */
const phone: WidthLook = {
  ...opening,
  list: { column: 358, list: 358, record: null, root: 358 },
  phoneBar: {
    controlRows: 1,
    named: "Open · 3",
    namePlace: true,
    namePlaceBox: { height: 36, width: 120, x: 16, y: 104 },
    newThread: 1,
    options: 1,
    optionsBox: { height: 36, width: 36, x: 300, y: 104 },
    panel: { drawn: true, pressed: ["Open · 3"], shutByEscape: true },
    phoneForm: true,
  },
  record: { column: 358, list: null, record: 358, root: 358 },
  requests: [...signedIn, readMark],
  sideways: ["the list", "the record", "the list again"].map((state) => ({
    clientWidth: 390,
    innerWidth: 390,
    scrollWidth: 390,
    state,
  })),
  sockets: { kept: ["/ws/presence"], out: ["/ws/live"] },
  width: 390,
};

/** One run's state where the preview draws the design. */
const design: LookState = { login: "threads-look", preview, widths: [wide, phone] };

/** The lines a run prints from the judge where the preview draws the design. */
const designLines = [
  "PASS: 1440 px: the page answers 200: GET /issues/ACME-12/threads?issue_page=new answered 200, after the development sign-in answered 302",
  "PASS: 1440 px: the page signs in: GET /auth/whoami answered 200 naming the login the development sign-in signed in",
  "PASS: 1440 px: Threads' root width equals the column's within 1 px: column 968 px, Threads 968 px",
  "PASS: 1440 px: the list takes the whole column: the list 968 px of Threads' 968 px, and no record column",
  `PASS: 1440 px: the row of controls above the list is main's ControlRow holding the search box, the switch "Thread list", Filter, View and New thread as its main action, in that order: from the left at x 24, 336, 590, 662, 860; New thread the bar's one action, filled (rgb(20, 71, 230))`,
  `PASS: 1440 px: the first row carries its kind word, its first line and its last activity: row t-41: kind "Question", a first line of 24 characters, last activity "2 days ago" (2026-12-04T09:30:00Z)`,
  `PASS: 1440 px: a press on the first row opens its record across the whole column with "Back to the list": the record 968 px of Threads' 968 px, no list beside it, "Back to the list" drawn`,
  `PASS: 1440 px: "Back to the list" brings the list back with that row aria-current="page": row t-41's link reads aria-current="page"`,
  "PASS: 1440 px: the issue's own agents stand first in New thread's chooser: options 1 to 3 of 5 are the issue's own agents, the 2 others after them",
  "PASS: 1440 px: each option keeps its place over 30 s while the shell reads the registry again: the order of its 5 options, read at the open and again after each of the 2 answers of GET /api/v1/agents in 30 s (at 12.9 s, 27.9 s), equals the first, with 2 agents the registry added after them",
  `PASS: 1440 px: one Tab from the chooser's filter puts the focus in the message box: from the caret New thread opened with, the empty box "Message" holds the focus`,
  `PASS: 1440 px: a choice in the chooser puts the focus in the message box: option 1 (role:planner-acme-12) chosen, the list shut, and the empty box "Message" holds the focus`,
  `LEFT OUT of "no request fails": GET /api/github/rest/repos/acme/widgets/pulls/12 answered 503`,
  "PASS: 1440 px: no request fails (the GitHub proxy's reads, /api/github/, left out; a read the page cancels itself, net::ERR_ABORTED, no failure): every request it counts answered under 400; left out: 1",
  "PASS: 1440 px: the page does not scroll sideways: the list 1440 of 1440 px, the record 1440 of 1440 px, the list again 1440 of 1440 px, New thread 1440 of 1440 px",
  "PASS: 390 px: the page answers 200: GET /issues/ACME-12/threads?issue_page=new answered 200, after the development sign-in answered 302",
  "PASS: 390 px: the page signs in: GET /auth/whoami answered 200 naming the login the development sign-in signed in",
  "PASS: 390 px: Threads' root width equals the column's within 1 px: column 358 px, Threads 358 px",
  "PASS: 390 px: the list takes the whole column: the list 358 px of Threads' 358 px, and no record column",
  `PASS: 390 px: the row of controls above the list is main's ControlRow in its phone form, with the choice that is on and its count in the name's place: the name place reads "Open · 3", the choice the switch marks on, before "Thread options" and New thread`,
  `PASS: 390 px: the first row carries its kind word, its first line and its last activity: row t-41: kind "Question", a first line of 24 characters, last activity "2 days ago" (2026-12-04T09:30:00Z)`,
  `PASS: 390 px: a press on the first row opens its record across the whole column with "Back to the list": the record 358 px of Threads' 358 px, no list beside it, "Back to the list" drawn`,
  `PASS: 390 px: "Back to the list" brings the list back with that row aria-current="page": row t-41's link reads aria-current="page"`,
  "PASS: 390 px: no request fails (the GitHub proxy's reads, /api/github/, left out; a read the page cancels itself, net::ERR_ABORTED, no failure): every request it counts answered under 400; left out: 0",
  "PASS: 390 px: the page does not scroll sideways: the list 390 of 390 px, the record 390 of 390 px, the list again 390 of 390 px",
  "PASS: no request other than a GET or a HEAD left the browser: 10 requests left the browser, each a GET or a HEAD, beside 2 live sockets (GET /ws/live); answered here with a 204 and sent nowhere: 2; websockets kept in the browser: 1",
  "all 25 assertions passed",
];

/** The design's state with its look at `width` changed by `change`. */
function changed(width: number, change: (look: WidthLook) => WidthLook): LookState {
  return {
    ...design,
    widths: design.widths.map((look) => (look.width === width ? change(look) : look)),
  };
}

test("where the preview draws the design, every one of the 25 assertions passes, each with its line", () => {
  expect(judge(design)).toEqual({ lines: designLines, passed: true });
});

test("the judge reads plain data: the design's state judges the same after a trip through JSON", () => {
  expect(judge(JSON.parse(JSON.stringify(design)))).toEqual(judge(design));
});

const broken: readonly (readonly [string, LookState, string])[] = [
  [
    "a bar that holds View before Filter",
    changed(1440, (look) => ({
      ...look,
      wideBar: {
        ...wideBar,
        parts: [
          { count: 1, part: "search", x: 24 },
          { count: 1, part: "switch", x: 336.4 },
          { count: 1, part: "filter", x: 662 },
          { count: 1, part: "view", x: 590 },
          { count: 1, part: "newThread", x: 860 },
        ],
      },
    })),
    `FAIL: 1440 px: the row of controls above the list is main's ControlRow holding the search box, the switch "Thread list", Filter, View and New thread as its main action, in that order: from the left the bar holds the search box, the switch "Thread list", View, Filter, New thread`,
  ],
  [
    "a chooser that puts an agent of no part in the issue before the issue's own",
    changed(1440, (look) => ({
      ...look,
      chooser: {
        ...chooser,
        options: [
          { name: "Other agent", target: "session:s-other" },
          ...options.filter(({ target }) => target !== "session:s-other"),
        ],
      },
    })),
    "FAIL: 1440 px: the issue's own agents stand first in New thread's chooser: option 1 (session:s-other) is no agent of the issue, and stands before option 4 (session:s-route), which is",
  ],
  [
    "a chooser whose rows move at the registry's second answer",
    changed(1440, (look) => ({
      ...look,
      registryAnswers: [firstAnswer, { at: 27_940, options: swapped, status: 200 }],
    })),
    "FAIL: 1440 px: each option keeps its place over 30 s while the shell reads the registry again: after the answer of GET /api/v1/agents at 27.9 s, option 2 is session:s-route where the open read role:implementer-acme-12",
  ],
  [
    "a look in whose 30 s the registry never answers",
    changed(1440, (look) => ({ ...look, registryAnswers: [] })),
    "FAIL: 1440 px: each option keeps its place over 30 s while the shell reads the registry again: no GET /api/v1/agents answered in the 30 s",
  ],
  [
    "a look in whose 30 s the registry answers only with a 503, and moves its rows after the 30 s",
    changed(1440, (look) => ({
      ...look,
      registryAnswers: [
        { at: 8_000, options: swapped, status: 503 },
        { at: 31_200, options: swapped, status: 200 },
      ],
    })),
    "FAIL: 1440 px: each option keeps its place over 30 s while the shell reads the registry again: no GET /api/v1/agents answered in the 30 s",
  ],
  [
    "a Tab from the chooser's filter that leaves the focus out of the message box",
    changed(1440, (look) => ({
      ...look,
      tab: { boxCharacters: 0, caret: true, focus: 'input "Filter agents"', inBox: false },
    })),
    `FAIL: 1440 px: one Tab from the chooser's filter puts the focus in the message box: the focus is on input "Filter agents"`,
  ],
  [
    "a request log that holds a PUT the fence did not answer",
    changed(390, (look) => ({
      ...look,
      requests: [...look.requests, sent("PUT", "/api/v1/me/threads/t-41/read", { status: 204 })],
    })),
    "FAIL: no request other than a GET or a HEAD left the browser: 1 left the browser: PUT /api/v1/me/threads/t-41/read",
  ],
  [
    "a request whose HTTP error is followed by a cancelled response body",
    changed(1440, (look) => ({
      ...look,
      requests: [
        ...look.requests,
        {
          answers: [{ status: 503 }, { failed: "net::ERR_ABORTED" }],
          answeredHere: false,
          method: "GET",
          url: `${preview}/api/v1/issues/ACME-12`,
        },
      ],
    })),
    "FAIL: 1440 px: no request fails (the GitHub proxy's reads, /api/github/, left out; a read the page cancels itself, net::ERR_ABORTED, no failure): 1 failed: GET /api/v1/issues/ACME-12 answered 503",
  ],
  [
    "a look whose runner stopped where the first row's record was not drawn",
    {
      ...design,
      widths: [
        {
          answer: wide.answer,
          firstRow: wide.firstRow,
          list: wide.list,
          requests: signedIn,
          sockets: wide.sockets,
          stopped: "its record is not drawn within 30 s",
          whoami: wide.whoami,
          wideBar,
          width: 1440,
        },
      ],
    },
    `FAIL: 1440 px: a press on the first row opens its record across the whole column with "Back to the list": its record is not drawn within 30 s`,
  ],
];

for (const [label, state, failure] of broken) {
  test(`${label} fails on the assertion that reads it, after the design's lines before it`, () => {
    const { lines, passed } = judge(state);
    expect({ before: lines.slice(0, -1), last: lines.at(-1), passed }).toEqual({
      before: designLines.slice(0, lines.length - 1),
      last: failure,
      passed: false,
    });
  });
}
