/** The judge of `threads-look.ts`, the browser look of check c-production of Threads' reviewed
 *  design (dispatch://INFRA-6935, Verification v15; plan v35, Implementing 8 and "After the
 *  merge"). The runner drives a preview in Chromium and reads the page; this module holds every
 *  assertion of the look. It takes what the runner read as plain data (`LookState`), never a node
 *  of the page or an object of Playwright's, passes or fails each assertion by its name in the
 *  look's order, and gives the lines the run prints (`judge`). So `threads-look.test.ts` runs every
 *  assertion against stand-in states with no browser, which is how a CI job runs this driver
 *  (INFRA-7756's rule: a job runs a driver's checks against stand-ins of what it reads;
 *  dispatch://INFRA-6935/comment/bcf36ec9-94ee-40df-b33a-28e87ea92854).
 *
 *  It sends no request, and imports no module of `packages/dispatch`: the control names and the
 *  words the runner finds the page's parts by are literals here (`CONTROL`, `WORDS`), each naming
 *  what it mirrors (INFRA-7756, R3). */
import type { Agent, IssueCollaboratorAgent, IssueDetails } from "@legion/contracts";

/** The two windows of the check, one column at a time in each, the column the page leaves being
 *  under 1,304 px (968 px at 1440 beside the Issue properties): the bar's form each draws, and
 *  whether the chooser's look runs there (Verification v15, c-production). */
export const WINDOWS = [
  { bar: "wide", chooser: true, height: 900, width: 1440 },
  { bar: "phone", chooser: false, height: 844, width: 390 },
] as const;

/** One window of `WINDOWS`. */
export type LookWindow = (typeof WINDOWS)[number];

/** How long the chooser's options are watched while the shell reads the registry again: an
 *  answer of the registry that comes later is no answer of the look. */
export const LOOK_MS = 30_000;

/** The longest the runner waits for one thing the page draws or one answer it reads. */
export const WAIT_MS = 30_000;

/** The `data-control` names the runner finds `main`'s shared controls by. Each is the value of the
 *  `CONTROL` member of `packages/dispatch/web/src/components/control-names.ts` its comment names,
 *  written here as a literal: no file of this directory imports a module of `packages/dispatch`
 *  from outside it (INFRA-7756, R3). */
export const CONTROL = {
  // web/src/components/control-names.ts, CONTROL.barAction
  barAction: "bar-action",
  // web/src/components/control-names.ts, CONTROL.controlRow
  controlRow: "control-row",
  // web/src/components/control-names.ts, CONTROL.displayMenu
  displayMenu: "display-menu",
  // web/src/components/control-names.ts, CONTROL.panelTrigger
  panelTrigger: "panel-trigger",
  // web/src/components/control-names.ts, CONTROL.searchBox
  searchBox: "search-box",
  // web/src/components/control-names.ts, CONTROL.segmentedControl
  segmentedControl: "segmented-control",
} as const;

/** The words the look reads, in the content decision's words (content v12; each line id names
 *  the line the word comes from). */
export const WORDS = {
  backToList: "Back to the list", // PH-4
  chooserFilter: "Filter agents", // NEW-5
  chooserList: "Agent options", // NEW-4
  filter: /^Filter( · \d+)?$/, // SF-4
  messageBox: "Message", // NEW-17
  newThread: "New thread", // NEW-1
  search: "Search threads", // SF-2
  threadList: "Thread list", // CH-9
  threadOptions: "Thread options", // PH-2
  threads: "Threads", // TC-1
  view: "View", // SF-9
} as const;

/** A row's kind (ROW-1, MSG-1, NOTE-1, ASK-1): a kind word whole, "Message" for an untargeted
 *  root, or "Message to" and then the agent. */
const KIND_LINE =
  /^(Comment|Comment on text|Note|Question|Approval request|Decision|Message)$|^Message to \S/;

/** The parts of the bar at 1440, in their order from the left: each by the name a line gives it,
 *  the `data-control` it carries, and the role and the name it is read by. New thread is the
 *  bar's one action, drawn filled as the page's main action. */
export const WIDE_BAR = [
  {
    control: CONTROL.searchBox,
    label: WORDS.search,
    name: "the search box",
    part: "search",
    role: "searchbox",
  },
  {
    control: CONTROL.segmentedControl,
    label: WORDS.threadList,
    name: `the switch "${WORDS.threadList}"`,
    part: "switch",
    role: "group",
  },
  {
    control: CONTROL.panelTrigger,
    label: WORDS.filter,
    name: "Filter",
    part: "filter",
    role: "button",
  },
  { control: CONTROL.displayMenu, label: WORDS.view, name: "View", part: "view", role: "button" },
  {
    control: CONTROL.barAction,
    label: WORDS.newThread,
    name: "New thread",
    part: "newThread",
    role: "button",
  },
] as const;

// =============================================================================================
// What the runner reads
// =============================================================================================

/** A box the page draws, in CSS pixels from the top left of its window. */
export interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** The widths of the column the page leaves (`[data-testid="issue-column"]` less its padding), of
 *  Threads' root and of its two columns, to a tenth of a pixel: a column not drawn is null. */
export interface Widths {
  readonly column: number;
  readonly list: number | null;
  readonly record: number | null;
  readonly root: number;
}

/** What the page's sideways scroll read in one state of the look. */
export interface Sideways {
  readonly clientWidth: number;
  readonly innerWidth: number;
  readonly scrollWidth: number;
  readonly state: string;
}

/** The document the page drew after the development sign-in. */
export interface PageAnswer {
  /** The page the look opens, which the sign-in names as its `next`. */
  readonly path: string;
  /** The status the development sign-in answered before its redirect; null where the document
   *  came with no sign-in before it. */
  readonly signIn: number | null;
  /** The document's status and address. */
  readonly status: number;
  readonly url: string;
}

/** The page's first answer of `GET /auth/whoami`: its status, and its body where that is JSON
 *  (null where it is not). */
interface WhoAmIRead {
  readonly body: unknown;
  readonly status: number;
}

/** One part of `WIDE_BAR`, as the bar holds it. */
export interface PartRead {
  readonly part: (typeof WIDE_BAR)[number]["part"];
  /** How many of it the bar holds. */
  readonly count: number;
  /** Its left edge, where the bar holds one and draws it. */
  readonly x: number | null;
}

/** The bar at 1440. */
export interface WideBarRead {
  /** How many `ControlRow` the list holds, and how many phone forms the bar draws. */
  readonly controlRows: number;
  readonly phoneForms: number;
  /** Each part of `WIDE_BAR`. */
  readonly parts: readonly PartRead[];
  /** How many actions the bar holds. */
  readonly actions: number;
  /** New thread's background colour, where the bar holds one New thread. */
  readonly fill: string | null;
  /** The bar's box and the list's first row's, where drawn. */
  readonly bar: Box | null;
  readonly firstRow: Box | null;
}

/** The panel "Thread options" that a press on that button opened. */
interface PanelRead {
  /** Whether it was drawn within `WAIT_MS`. */
  readonly drawn: boolean;
  /** The words of each button its switch "Thread list" marks pressed (`aria-pressed="true"`). */
  readonly pressed: readonly string[];
  /** Whether Escape shut it within `WAIT_MS`. */
  readonly shutByEscape: boolean;
}

/** The bar at 390. */
export interface PhoneBarRead {
  /** How many `ControlRow` the list holds. */
  readonly controlRows: number;
  /** Whether the bar's phone form, and the name place in it, were drawn within `WAIT_MS`. */
  readonly phoneForm: boolean;
  readonly namePlace: boolean;
  /** The words of the name place. */
  readonly named: string;
  /** How many "Thread options" buttons and New thread actions the phone form holds. */
  readonly options: number;
  readonly newThread: number;
  /** The boxes of the name place and of "Thread options", where the form holds one and draws it. */
  readonly namePlaceBox: Box | null;
  readonly optionsBox: Box | null;
  /** The panel a press on "Thread options" opened; null where the runner pressed none, the phone
   *  form holding no one such button. */
  readonly panel: PanelRead | null;
}

/** The list's row ids in DOM order, with the first row's kind, first line, and last activity's
 *  `datetime` and words; "" where the row draws none. */
export interface FirstRowRead {
  readonly age: string;
  readonly datetime: string;
  readonly firstLine: string;
  readonly order: readonly string[];
  readonly kind: string;
}

/** One option of the chooser's open list: its address, the end of its id (`MultiSelect`'s
 *  `optionId`), and its name. */
export interface ChooserOption {
  readonly name: string;
  readonly target: string;
}

/** What the look reads of the page's answer of the issue (`GET /api/v1/issues/{key}`): the route's
 *  holder and the claim's holder. */
export type IssueRead = Pick<IssueDetails, "route_holder"> & {
  readonly claim: {
    readonly actor: Pick<NonNullable<IssueDetails["claim"]>["actor"], "id" | "kind">;
  } | null;
};

/** What the look reads of the page's answer of the issue's agents
 *  (`GET /api/v1/issues/{key}/collaborators`): each one's session and the Legion role it holds. */
export interface CollaboratorsRead {
  readonly agents:
    | readonly (Pick<IssueCollaboratorAgent, "session_id"> & {
        readonly legion: Pick<NonNullable<IssueCollaboratorAgent["legion"]>, "role_token"> | null;
      })[]
    | null;
}

/** What the look reads of one agent of the page's answer of the registry (`GET /api/v1/agents`). */
export type RegistryAgent = Pick<Agent, "roles" | "session_id">;

/** New thread's chooser at its open. */
export interface ChooserOpenRead {
  /** The options of its open list, in order, once two reads a quarter second apart agreed. */
  readonly options: readonly ChooserOption[];
  /** The page's own last answers by then of the reads that name the issue's own agents; null
   *  where the page had none. */
  readonly collaborators: CollaboratorsRead | null;
  readonly issue: IssueRead | null;
  readonly registry: readonly RegistryAgent[] | null;
}

/** One answer of the page's `GET /api/v1/agents` after the chooser's open read. */
export interface RegistryAnswerRead {
  /** When it came, in ms after the open read. */
  readonly at: number;
  /** The options of the chooser's list, in order, read once the page drew the answer. */
  readonly options: readonly ChooserOption[];
  readonly status: number;
}

/** Where the focus went: whether the message box held it within `WAIT_MS`, the element that held
 *  it then as a line names it, and how many characters the box held. */
export interface FocusRead {
  readonly boxCharacters: number;
  readonly focus: string;
  readonly inBox: boolean;
}

/** One Tab from the chooser's filter: also whether the caret stood in the filter as New thread
 *  opened, before the runner put it there. */
interface TabRead extends FocusRead {
  readonly caret: boolean;
}

/** A press on the chooser's first option: also its address, and whether the list shut within
 *  `WAIT_MS`. */
interface ChoiceRead extends FocusRead {
  readonly chosen: string;
  readonly listShut: boolean;
}

/** How a request ended: its answer's status, or the browser's failure text (`net::…`). */
export type RequestAnswer = { readonly status: number } | { readonly failed: string };

/** One request the browser sent at one width, as the runner's write fence met it. */
export interface LoggedRequest {
  /** Each response or network failure read before the runner stopped reading the page. A
   *  response followed by a cancelled body keeps both, so cancellation cannot hide an HTTP error. */
  readonly answers: readonly RequestAnswer[];
  /** Whether the fence answered it here with a 204, so that it never left the browser. */
  readonly answeredHere: boolean;
  readonly method: string;
  readonly url: string;
}

/** The websockets of one width, by path: the live sockets the fence let through, and the others,
 *  which it kept in the browser. */
interface Sockets {
  readonly kept: readonly string[];
  readonly out: readonly string[];
}

/** What each assertion of one width reads, in the look's order. The runner reads them in that
 *  order and sets each once it has read it; where the page does not give one, the runner reads no
 *  further, and that one and every later one stay unset. */
export interface WidthFacts {
  readonly answer?: PageAnswer;
  /** Null where the page sent no `GET /auth/whoami` within `WAIT_MS`. */
  readonly whoami?: WhoAmIRead | null;
  /** The widths with the list drawn, once two reads a quarter second apart agreed. */
  readonly list?: Widths;
  readonly wideBar?: WideBarRead;
  readonly phoneBar?: PhoneBarRead;
  readonly firstRow?: FirstRowRead;
  /** The widths with the first row's record open, once two reads agreed. */
  readonly record?: Widths;
  /** The first row's link after "Back to the list": its `aria-current` once it read "page", or the
   *  last it read within `WAIT_MS`. */
  readonly back?: { readonly current: string | null };
  readonly chooser?: ChooserOpenRead;
  /** Each answer of `GET /api/v1/agents` in the `LOOK_MS` after the open read. */
  readonly registryAnswers?: readonly RegistryAnswerRead[];
  readonly tab?: TabRead;
  readonly choice?: ChoiceRead;
  /** The page's sideways scroll in each state of the look. */
  readonly sideways?: readonly Sideways[];
}

/** What the runner read at one width. */
export interface WidthLook extends WidthFacts {
  /** Every request the width's browser context sent, in order. */
  readonly requests: readonly LoggedRequest[];
  readonly sockets: Sockets;
  /** Why the runner read no further, where the page did not give a fact: the first line of what it
   *  met, such as an element not drawn within `WAIT_MS`. */
  readonly stopped?: string;
  readonly width: number;
}

/** What the runner read in one run. */
export interface LookState {
  /** The login the development sign-in signed in. */
  readonly login: string;
  /** The preview's origin. */
  readonly preview: string;
  /** What it read at each width of `WINDOWS` it reached, in their order. */
  readonly widths: readonly WidthLook[];
}

// =============================================================================================
// The judgement
// =============================================================================================

/** Where a request went, as a line names it: the path and query on the preview, the whole address
 *  elsewhere. */
export function where(address: string, preview: string): string {
  const url = new URL(address);
  return url.host === new URL(preview).host
    ? `${url.pathname}${url.search}`
    : `${url.origin}${url.pathname}`;
}

/** Whether a request counts toward "no request fails": each request the browser sent, but a read
 *  of the preview's GitHub proxy (`/api/github/`). A preview's fake GitHub holds nothing of the
 *  repository, so a failure there says nothing about the merge
 *  (dispatch://INFRA-6935/comment/8ed7cd67-c2ea-4415-9501-3a529bfe29c2). Which requests count is
 *  check c-production's own decision, so this one predicate is where it changes. */
function counts(address: string, preview: string): boolean {
  const url = new URL(address);
  return !(url.host === new URL(preview).host && url.pathname.startsWith("/api/github/"));
}

/** Which of the chooser's addresses are the issue's own agents: the route's holder, the claim's
 *  holder and the issue's agents (spec R4), each by its session, a role the issue records, or the
 *  role its live session holds in the registry (the last session that lists a role holds it). */
function ownAgents(open: ChooserOpenRead): {
  readonly own: (target: string) => boolean;
  readonly sessions: number;
} {
  const { collaborators, issue, registry } = open;
  const missing = (route: string) =>
    new Error(`the page held no answer of GET ${route} once the chooser's options held still`);
  if (issue === null) throw missing("/api/v1/issues/{key}");
  if (collaborators === null) throw missing("/api/v1/issues/{key}/collaborators");
  if (registry === null) throw missing("/api/v1/agents");
  const sessions = new Set<string>();
  if (issue.route_holder !== null) sessions.add(issue.route_holder);
  if (issue.claim?.actor.kind === "session") sessions.add(issue.claim.actor.id);
  const roles = new Set<string>();
  for (const agent of collaborators.agents ?? []) {
    sessions.add(agent.session_id);
    if (agent.legion !== null) roles.add(agent.legion.role_token);
  }
  const holders = new Map<string, string>();
  for (const agent of registry) {
    for (const role of agent.roles ?? []) holders.set(role, agent.session_id);
  }
  for (const [role, session] of holders) {
    if (sessions.has(session)) roles.add(role);
  }
  return {
    own: (target) =>
      target.startsWith("session:")
        ? sessions.has(target.slice("session:".length))
        : target.startsWith("role:") && roles.has(target.slice("role:".length)),
    sessions: sessions.size,
  };
}

/** An assertion that failed: its name, then what it read. */
class Failed extends Error {}

/** The lines given so far, and how many assertions passed. */
interface Judging {
  readonly lines: string[];
  passed: number;
}

/** Runs one assertion: `read` answers what it read where the assertion holds and throws what it
 *  read where it does not. A pass gives its line; a failure ends the judgement. */
function check(judging: Judging, name: string, read: () => string): void {
  let reading: string;
  try {
    reading = read();
  } catch (error) {
    throw new Failed(`${name}: ${error instanceof Error ? error.message : String(error)}`);
  }
  judging.passed += 1;
  judging.lines.push(`PASS: ${name}: ${reading}`);
}

/** The assertions of one width, in the look's order. */
function judgeWidth(judging: Judging, state: LookState, size: LookWindow): void {
  const at = `${size.width} px`;
  const look = state.widths.find((one) => one.width === size.width);
  /** The fact an assertion reads; where the runner did not read it, the assertion fails with why. */
  const fact = <T>(read: (facts: WidthLook) => T | undefined): T => {
    if (look === undefined) throw new Error(`the runner read nothing at ${at}`);
    const value = read(look);
    if (value === undefined) throw new Error(look.stopped ?? "the runner read nothing for it");
    return value;
  };

  check(judging, `${at}: the page answers 200`, () => {
    const answer = fact((facts) => facts.answer);
    const signedIn =
      answer.signIn === null
        ? "with no sign-in before it"
        : `after the development sign-in answered ${answer.signIn}`;
    if (answer.status !== 200) {
      throw new Error(`GET ${answer.path} answered ${answer.status}, ${signedIn}`);
    }
    return `GET ${where(answer.url, state.preview)} answered 200, ${signedIn}`;
  });

  check(judging, `${at}: the page signs in`, () => {
    const read = fact((facts) => facts.whoami);
    if (read === null) throw new Error(`the page sent no GET /auth/whoami in ${WAIT_MS / 1000} s`);
    const body: object = typeof read.body === "object" && read.body !== null ? read.body : {};
    if (read.status !== 200) {
      const code = "code" in body ? ` ${String(body.code)}` : "";
      throw new Error(
        `GET /auth/whoami answered ${read.status}${code}, so the page draws no signed-in view`
      );
    }
    const named = "login" in body ? String(body.login) : "";
    if (named !== state.login.toLowerCase()) {
      throw new Error(
        `GET /auth/whoami names "${named}", not the login signed in, "${state.login}"`
      );
    }
    return "GET /auth/whoami answered 200 naming the login the development sign-in signed in";
  });

  check(judging, `${at}: Threads' root width equals the column's within 1 px`, () => {
    const widths = fact((facts) => facts.list);
    if (widths.column === 0) throw new Error("the page draws no column [data-testid=issue-column]");
    if (Math.abs(widths.root - widths.column) > 1) {
      throw new Error(`Threads is ${widths.root} px in a column of ${widths.column} px`);
    }
    return `column ${widths.column} px, Threads ${widths.root} px`;
  });

  check(judging, `${at}: the list takes the whole column`, () => {
    const widths = fact((facts) => facts.list);
    if (widths.record !== null) throw new Error(`a record column of ${widths.record} px is drawn`);
    if (widths.list === null || Math.abs(widths.list - widths.root) > 1) {
      throw new Error(`the list is ${widths.list ?? 0} px of Threads' ${widths.root} px`);
    }
    return `the list ${widths.list} px of Threads' ${widths.root} px, and no record column`;
  });

  if (size.bar === "wide") {
    check(
      judging,
      `${at}: the row of controls above the list is main's ControlRow holding the search box, the switch "${WORDS.threadList}", Filter, View and New thread as its main action, in that order`,
      () => wideBar(fact((facts) => facts.wideBar))
    );
  } else {
    check(
      judging,
      `${at}: the row of controls above the list is main's ControlRow in its phone form, with the choice that is on and its count in the name's place`,
      () => phoneBar(fact((facts) => facts.phoneBar))
    );
  }

  check(
    judging,
    `${at}: the first row carries its kind word, its first line and its last activity`,
    () => {
      const row = fact((facts) => facts.firstRow);
      if (!KIND_LINE.test(row.kind)) throw new Error(`its kind reads "${row.kind}", no kind word`);
      if (row.firstLine === "") throw new Error("it draws no first line");
      if (Number.isNaN(Date.parse(row.datetime)) || row.age === "") {
        throw new Error(`its last activity reads "${row.age}" at "${row.datetime}"`);
      }
      const id = row.order[0] ?? "";
      const kindWord = row.kind.startsWith("Message to ") ? "Message to and its agent" : row.kind;
      return `row ${id}: kind "${kindWord}", a first line of ${row.firstLine.length} characters, last activity "${row.age}" (${row.datetime})`;
    }
  );

  check(
    judging,
    `${at}: a press on the first row opens its record across the whole column with "${WORDS.backToList}"`,
    () => {
      const widths = fact((facts) => facts.record);
      if (widths.list !== null) throw new Error(`the list stays beside it, ${widths.list} px`);
      if (widths.record === null || Math.abs(widths.record - widths.root) > 1) {
        throw new Error(`the record is ${widths.record ?? 0} px of Threads' ${widths.root} px`);
      }
      return `the record ${widths.record} px of Threads' ${widths.root} px, no list beside it, "${WORDS.backToList}" drawn`;
    }
  );

  check(
    judging,
    `${at}: "${WORDS.backToList}" brings the list back with that row aria-current="page"`,
    () => {
      const id = fact((facts) => facts.firstRow).order[0] ?? "";
      const { current } = fact((facts) => facts.back);
      if (current !== "page") {
        throw new Error(`row ${id}'s link reads aria-current="${current ?? ""}"`);
      }
      return `row ${id}'s link reads aria-current="page"`;
    }
  );

  if (size.chooser) {
    check(judging, `${at}: the issue's own agents stand first in New thread's chooser`, () => {
      const open = fact((facts) => facts.chooser);
      const { own, sessions } = ownAgents(open);
      const first = open.options;
      const owned = first.map((option) => own(option.target));
      const count = owned.filter(Boolean).length;
      if (count === 0) {
        throw new Error(
          `none of its ${first.length} options is one of the issue's ${sessions} agents`
        );
      }
      const stray = owned.indexOf(false);
      const last = owned.lastIndexOf(true);
      if (stray >= 0 && stray < last) {
        throw new Error(
          `option ${stray + 1} (${first[stray]?.target}) is no agent of the issue, and stands before option ${last + 1} (${first[last]?.target}), which is`
        );
      }
      return count === first.length
        ? `all ${count} options are the issue's own agents`
        : `options 1 to ${count} of ${first.length} are the issue's own agents, the ${first.length - count} others after them`;
    });

    check(
      judging,
      `${at}: each option keeps its place over 30 s while the shell reads the registry again`,
      () => {
        const first = fact((facts) => facts.chooser).options;
        const answers = fact((facts) => facts.registryAnswers).filter(
          (answer) => answer.status < 400 && answer.at <= LOOK_MS
        );
        let added = 0;
        for (const answer of answers) {
          const now = answer.options;
          const moved = first.findIndex((option, place) => now[place]?.target !== option.target);
          if (moved >= 0) {
            throw new Error(
              `after the answer of GET /api/v1/agents at ${(answer.at / 1000).toFixed(1)} s, option ${moved + 1} is ${now[moved]?.target ?? "gone"} where the open read ${first[moved]?.target}`
            );
          }
          added = now.length - first.length;
        }
        if (answers.length === 0) {
          throw new Error(`no GET /api/v1/agents answered in the ${LOOK_MS / 1000} s`);
        }
        return `the order of its ${first.length} options, read at the open and again after each of the ${answers.length} answers of GET /api/v1/agents in ${LOOK_MS / 1000} s (at ${answers.map((answer) => `${(answer.at / 1000).toFixed(1)} s`).join(", ")}), equals the first${added > 0 ? `, with ${added} agents the registry added after them` : ""}`;
      }
    );

    check(
      judging,
      `${at}: one Tab from the chooser's filter puts the focus in the message box`,
      () => {
        const tab = fact((facts) => facts.tab);
        if (!tab.inBox) throw new Error(`the focus is on ${tab.focus}`);
        if (tab.boxCharacters !== 0) {
          throw new Error(`the box holds ${tab.boxCharacters} characters`);
        }
        return `${tab.caret ? "from the caret New thread opened with" : "from the filter the driver focused"}, the empty box "${WORDS.messageBox}" holds the focus`;
      }
    );

    check(judging, `${at}: a choice in the chooser puts the focus in the message box`, () => {
      const choice = fact((facts) => facts.choice);
      if (!choice.listShut) throw new Error("the chooser's list stays open");
      if (!choice.inBox) throw new Error(`the focus is on ${choice.focus}`);
      if (choice.boxCharacters !== 0) {
        throw new Error(`the box holds ${choice.boxCharacters} characters`);
      }
      return `option 1 (${choice.chosen}) chosen, the list shut, and the empty box "${WORDS.messageBox}" holds the focus`;
    });
  }

  check(
    judging,
    `${at}: no request fails (the GitHub proxy's reads, /api/github/, left out; a read the page cancels itself, net::ERR_ABORTED, no failure)`,
    () => {
      const failures: string[] = [];
      let leftOut = 0;
      for (const request of fact((facts) => facts.requests)) {
        // A request the fence answered itself never left the browser: it is in neither list.
        if (request.answeredHere) continue;
        for (const answer of request.answers) {
          const failed =
            "status" in answer ? answer.status >= 400 : answer.failed !== "net::ERR_ABORTED";
          const line = `${request.method} ${where(request.url, state.preview)} ${
            "status" in answer ? `answered ${answer.status}` : `failed: ${answer.failed}`
          }`;
          if (counts(request.url, state.preview)) {
            if (failed) failures.push(line);
            continue;
          }
          leftOut += 1;
          judging.lines.push(`LEFT OUT of "no request fails": ${line}`);
        }
      }
      if (failures.length > 0) {
        throw new Error(
          `${failures.length} failed: ${failures.slice(0, 5).join("; ")}${failures.length > 5 ? "; …" : ""}`
        );
      }
      return `every request it counts answered under 400; left out: ${leftOut}`;
    }
  );

  check(judging, `${at}: the page does not scroll sideways`, () => {
    const readings = fact((facts) => facts.sideways);
    const wide = readings.find(
      (reading) => reading.innerWidth !== size.width || reading.scrollWidth > reading.clientWidth
    );
    if (wide !== undefined) {
      throw new Error(
        `with ${wide.state} the page is ${wide.scrollWidth} px wide in a ${wide.clientWidth} px window of ${wide.innerWidth} px`
      );
    }
    return readings
      .map((reading) => `${reading.state} ${reading.scrollWidth} of ${reading.clientWidth} px`)
      .join(", ");
  });
}

/** The bar at 1440: `main`'s `ControlRow` above the rows, holding the parts of `WIDE_BAR` in their
 *  order from the left, New thread its one action, drawn filled as the page's main action. */
function wideBar(bar: WideBarRead): string {
  if (bar.controlRows !== 1) throw new Error(`the list holds ${bar.controlRows} ControlRow`);
  if (bar.phoneForms > 0) throw new Error("the bar draws its phone form");
  const placed: [string, number][] = [];
  for (const { name, part } of WIDE_BAR) {
    const read = bar.parts.find((one) => one.part === part);
    const found = read?.count ?? 0;
    if (read === undefined || found !== 1) throw new Error(`the bar holds ${found} of ${name}`);
    if (read.x === null) throw new Error(`${name} is not drawn`);
    placed.push([name, read.x]);
  }
  const order = [...placed].sort((one, other) => one[1] - other[1]).map(([name]) => name);
  if (order.join() !== WIDE_BAR.map(({ name }) => name).join()) {
    throw new Error(`from the left the bar holds ${order.join(", ")}`);
  }
  if (bar.actions !== 1) {
    throw new Error(`the bar holds ${bar.actions} actions, not New thread alone`);
  }
  if (bar.fill === null || bar.fill === "transparent" || bar.fill === "rgba(0, 0, 0, 0)") {
    throw new Error("New thread is drawn quiet, not filled as the page's main action");
  }
  if (bar.bar === null) throw new Error("the bar is not drawn");
  if (bar.firstRow === null) throw new Error("the first row is not drawn");
  if (bar.bar.y + bar.bar.height > bar.firstRow.y + 0.5) {
    throw new Error("the bar does not stand above the rows");
  }
  return `from the left at x ${placed.map(([, x]) => Math.round(x)).join(", ")}; New thread the bar's one action, filled (${bar.fill})`;
}

/** The bar at 390: `main`'s `ControlRow` in its phone form, whose name place holds the choice that
 *  is on, with its count, as the switch in "Thread options" marks it pressed. */
function phoneBar(bar: PhoneBarRead): string {
  const wait = `${WAIT_MS / 1000} s`;
  if (bar.controlRows !== 1) throw new Error(`the list holds ${bar.controlRows} ControlRow`);
  if (!bar.phoneForm) throw new Error(`the bar's phone form is not drawn within ${wait}`);
  if (!bar.namePlace) throw new Error(`the phone form's name place is not drawn within ${wait}`);
  for (const [name, count] of [
    [WORDS.threadOptions, bar.options],
    [WORDS.newThread, bar.newThread],
  ] as const) {
    if (count !== 1) throw new Error(`the phone form holds no "${name}"`);
  }
  if (bar.namePlaceBox === null) throw new Error("the name place is not drawn");
  if (bar.optionsBox === null) throw new Error(`${WORDS.threadOptions} is not drawn`);
  if (bar.namePlaceBox.x > bar.optionsBox.x) {
    throw new Error("the name place does not lead the phone form");
  }
  if (bar.panel === null || !bar.panel.drawn) {
    throw new Error(`the panel "${WORDS.threadOptions}" is not drawn within ${wait}`);
  }
  if (!bar.panel.shutByEscape) {
    throw new Error(`Escape does not shut the panel "${WORDS.threadOptions}"`);
  }
  const on = bar.panel.pressed.length === 1 ? (bar.panel.pressed[0] ?? "") : "";
  if (on === "") throw new Error(`the panel's switch "${WORDS.threadList}" marks no choice on`);
  if (bar.named !== on) {
    throw new Error(`the name place reads "${bar.named}" where the switch marks "${on}" on`);
  }
  return `the name place reads "${bar.named}", the choice the switch marks on, before "${WORDS.threadOptions}" and New thread`;
}

/** The look's last assertion: every request that left the browser, at either width, was a GET or
 *  a HEAD. */
function fenceReading(state: LookState): string {
  const requests = state.widths.flatMap((look) => look.requests);
  const left = requests.filter((request) => !request.answeredHere);
  const writes = left.filter((request) => request.method !== "GET" && request.method !== "HEAD");
  if (writes.length > 0) {
    throw new Error(
      `${writes.length} left the browser: ${writes
        .slice(0, 5)
        .map((request) => `${request.method} ${where(request.url, state.preview)}`)
        .join(", ")}`
    );
  }
  const out = state.widths.flatMap((look) => look.sockets.out);
  const kept = state.widths.flatMap((look) => look.sockets.kept);
  return `${left.length} requests left the browser, each a GET or a HEAD, beside ${out.length} live sockets (GET /ws/live); answered here with a 204 and sent nowhere: ${requests.length - left.length}; websockets kept in the browser: ${kept.length}`;
}

/** What the look concludes from `state`: the lines the run prints after the runner's own, which
 *  are one `PASS: <assertion>: <what it read>` line for each assertion that holds, in the look's
 *  order (each width's in `WINDOWS`' order, then the write fence's), with each request left out of
 *  "no request fails" on a `LEFT OUT` line before that assertion's; and a last line, `all N
 *  assertions passed`, or the first failure, `FAIL: <assertion>: <what it read>`, after which no
 *  assertion runs. `passed` is the run's exit 0. */
export function judge(state: LookState): { readonly lines: string[]; readonly passed: boolean } {
  const judging: Judging = { lines: [], passed: 0 };
  try {
    for (const size of WINDOWS) judgeWidth(judging, state, size);
    check(judging, "no request other than a GET or a HEAD left the browser", () =>
      fenceReading(state)
    );
  } catch (error) {
    if (!(error instanceof Failed)) throw error;
    judging.lines.push(`FAIL: ${error.message}`);
    return { lines: judging.lines, passed: false };
  }
  judging.lines.push(`all ${judging.passed} assertions passed`);
  return { lines: judging.lines, passed: true };
}
