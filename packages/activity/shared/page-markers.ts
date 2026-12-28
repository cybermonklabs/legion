import { type Selection, type Window, windowSchema } from "./contract";

/** Header on each Activity data read. */
export const readHeader = "Activity-Read";
/** The reasons a page sends a read. */
export const readRoles = ["first", "ahead", "window", "custom", "press", "refresh"] as const;
/** The reason the original attempt was sent. */
export type ReadRole = (typeof readRoles)[number];
/** A read's role, one-based attempt number and requested window. */
export interface ReadTag {
  role: ReadRole;
  attempt: number;
  window: string;
}

/** Encodes the read tag for the request header. */
export function formatReadTag(tag: ReadTag): string {
  return `role=${tag.role}; attempt=${tag.attempt}; window=${tag.window}`;
}

/** Reads a valid tag from a request header, or null. */
export function parseReadTag(value: string | null): ReadTag | null {
  const match = value?.match(/^role=([a-z]+); attempt=([1-9][0-9]*); window=([^;\s]+)$/u);
  if (!match) return null;
  const role = readRoles.find((candidate) => candidate === match[1]);
  const attempt = Number(match[2]);
  const window = match[3];
  if (!role || !Number.isSafeInteger(attempt) || !window) return null;
  if (window !== "24h" && window !== "168h") {
    const [from, to, ...extra] = window.split("/");
    if (extra.length || !windowSchema.safeParse({ from, to }).success) return null;
  }
  return { role, attempt, window };
}

/** The address window for which a page requests an answer. */
export function windowKey(window: Selection["window"]): string {
  return "hours" in window ? `${window.hours}h` : answerWindowKey(window);
}

/** Actual bounds in an answer's receipt, which may cover less than the requested window. */
export function answerWindowKey(window: Window): string {
  return `${window.from}/${window.to}`;
}

/** Target window while the page holds its previous answer. */
export const pendingAttribute = "data-window-pending";
/** Requested window of the answer currently on screen. */
export const contentWindowAttribute = "data-content-window";
/** Actual bounds of the answer currently on screen. */
export const answerWindowAttribute = "data-answer-window";
/** Shell displayed when the address cannot select a page. */
export const emptyShellClass = "shell-empty";
/** Class of the read error alert. */
export const loadErrorClass = "load-error";
/** Read errors, excluding update notices. */
export const loadErrorSelector = `.${loadErrorClass}[role=alert]`;
/** Class of a standalone loading status. */
export const loadingClass = "loading";
/** Class of the notice shown while the server warms. */
export const warmingClass = "warming-notice";
/** Loading marker for a status that uses local styling. */
export const loadingAttribute = "data-loading";
/** Any loading or warming status. */
export const loadingSelector = `.${loadingClass}, .${warmingClass}, [${loadingAttribute}]`;
/** Marker on the selected window control. */
export const windowControlAttribute = "data-window-control";
/** Value of the option that opens the custom window form. */
export const customWindowOption = "custom";
/** Marker on the custom window form. */
export const customWindowFormAttribute = "data-custom-window";
/** Names of the lower and upper bounds in the custom window form. */
export const customWindowInputs = { from: "from", to: "to" } as const;
/** Marker on a Timeline with rows. */
export const timelineResultTestId = "timeline-result";
/** Marker on a Timeline with no rows for the selection. */
export const timelineEmptyTestId = "timeline-empty";
/** Class of the Timeline minimap plot. */
export const minimapPlotClass = "minimap-plot";
/** Level of a Timeline row. */
export const rowLevelAttribute = "data-level";
/** Group key carried by each of its rows. */
export const rowGroupAttribute = "data-group-key";
/** Role key carried by a Timeline role or session row. */
export const rowRoleAttribute = "data-role-key";
/** Empty-state marker for Pulls under an experiment selection. */
export const pullsExperimentEmpty = { "data-empty": "experiments" } as const;
/** Key of the row shown in the inspector. */
export const inspectorAttribute = "data-inspector";
/** Value of an inspector tab. */
export const tabAttribute = "data-tab";
/** Distinct reads each surface starts for another offered window. */
export const readAheadParts = { experiment: 1, timeline: 1, overview: 2 } as const;
/** HTML-started reads waiting for the page to take them by address. */
export const preloadGlobal = "__activityPreload";
/** Globals published by the page instrument. */
export const instrumentGlobals = {
  reads: "__speedReads",
  frame: "__speedFrame",
  paint: "__speedPaint",
  press: "__speedPress",
  state: "__speedState",
} as const;
/** Pages that expose the window and press markers. */
export const pageNames = ["experiment", "timeline", "overview"] as const;
/** A page that exposes the window and press markers. */
export type PageName = (typeof pageNames)[number];
/** The controls that the instrument can press. */
export type PressTarget =
  | "row"
  | "role"
  | "inspect"
  | "tab-time"
  | "inspect-session"
  | "tab-transcript"
  | "tab-skills";

const timelineResult = `[data-testid="${timelineResultTestId}"]`;
const groupRow = `${timelineResult} .row-label[${rowGroupAttribute}]:not([${rowLevelAttribute}="role"]):not([${rowLevelAttribute}="session"])`;
const roleRow = `${timelineResult} .row-label[${rowLevelAttribute}="role"][${rowGroupAttribute}]`;
const sessionRow = `${timelineResult} .row-label[${rowLevelAttribute}="session"]`;
const closedFold = ' > button.fold[aria-expanded="false"]';
const experimentDisclosure = [
  'main section[aria-labelledby="experiment-roles"] li > details:not([open]) > summary',
];

function bothScopes(selector: string) {
  return { experiments: [selector], other: [selector] };
}

/** Ordered alternatives for the first visible control of each declared press. */
export const pressTargets: Record<
  PageName,
  Partial<Record<PressTarget, { experiments: readonly string[]; other: readonly string[] }>>
> = {
  experiment: { row: { experiments: experimentDisclosure, other: experimentDisclosure } },
  overview: {
    row: {
      experiments: [
        "main .overview-lagging > details:not([open]) > summary",
        "main details.coverage:not([open]) > summary",
      ],
      other: ["main li.overview-item > details:not([open]) > summary"],
    },
  },
  timeline: {
    row: bothScopes(groupRow + closedFold),
    role: bothScopes(roleRow + closedFold),
    inspect: bothScopes(`${groupRow} > button.row-title`),
    "inspect-session": bothScopes(`${sessionRow} > button.row-title`),
    "tab-time": bothScopes(`[${inspectorAttribute}] [role="tab"][${tabAttribute}="time"]`),
    "tab-transcript": bothScopes(
      `[${inspectorAttribute}] [role="tab"][${tabAttribute}="transcript"]`
    ),
    "tab-skills": bothScopes(`[${inspectorAttribute}] [role="tab"][${tabAttribute}="skills"]`),
  },
};

/** Page state visible through the DOM markers, independent of layout. */
export interface PageReading {
  state: "content" | "error" | "empty" | "loading" | null;
  contentWindow: string | null;
  pendingWindow: string | null;
}

/** Reads the drawn answer and pending target from the live page. */
export function readPage(doc: Document, page: PageName): PageReading {
  const contentWindow =
    doc.querySelector(`main[${contentWindowAttribute}]`)?.getAttribute(contentWindowAttribute) ??
    null;
  const pendingWindow =
    doc.querySelector(`[${pendingAttribute}]`)?.getAttribute(pendingAttribute) ?? null;
  let state: PageReading["state"] = null;
  if (doc.querySelector(loadErrorSelector)) state = "error";
  else if (doc.querySelector(`main.${emptyShellClass}`)) state = "empty";
  else if (doc.querySelector(loadingSelector)) state = "loading";
  else if (
    contentWindow !== null &&
    (page !== "timeline" ||
      doc.querySelector(`${timelineResult}, [data-testid="${timelineEmptyTestId}"]`))
  )
    state = "content";
  return { state, contentWindow, pendingWindow };
}
