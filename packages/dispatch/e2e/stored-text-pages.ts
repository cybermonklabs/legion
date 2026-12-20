/** Every page and view of the dashboard, by what the parse counter (`e2e/parse-count.e2e.ts`)
 *  does with it: the surfaces of that spec that walk it, or that it draws no stored text and is
 *  walked all the same, or why no surface walks it. The views are each route of the two-builds
 *  walk's list (`walkRoutes`, which `e2e/__tests__/two-builds-routes.test.ts` holds to the router
 *  in `web/src/app.tsx`), each view of today's issue page (its tabs, `ISSUE_TABS`, which hold the
 *  tabs of `PLAIN_ISSUE_TABS`, and an artifact's page) and each view of the new issue page
 *  (`?issue_page=new`: the issue's own address, which opens Dashboard, the views of
 *  `ROUTE_PRESETS` in `web/src/features/issue-page/issue-address.ts`, a thread's record and
 *  History). `e2e/__tests__/stored-text-pages.test.ts` holds the inventory to those lists both
 *  ways, and `e2e/parse-count.e2e.ts` walks `storedTextSurfaces`, in this order.
 *
 *  An exclusion is one of two kinds: a text Dispatch does not store (a live turn's streamed
 *  frames); and an edit path, where the writer's editor takes the stored text in as Markdown.
 *
 *  This module holds data only, and imports types alone, so the bun test reads it without
 *  Playwright and the browser spec reads it without the web build. */
import type { Preset } from "../web/src/features/issue-page/page-words";
import type { IssueTab } from "../web/src/features/refs/page-routes";
import type { walkRoutes } from "./two-builds-routes";

/** The surfaces of `e2e/parse-count.e2e.ts`, in the order it walks them, each named for the page
 *  or view it opens and what it waits for there. The last ten open pages that draw no stored
 *  text (the entries marked `drawsNoStoredText` below), so a page misread as one that draws none
 *  and that parses is caught by the counts rather than by reading its view alone. */
export const storedTextSurfaces = [
  "the issue page",
  "the decisions panel",
  "the Inbox",
  "the activity feed",
  "a past version",
  "the search palette",
  "a reference preview",
  "a block reference's card",
  "Done",
  "the Replies page",
  "the Agents page",
  "the Broadcasts page",
  "a component's page",
  "the architecture page, into a component",
  "the new issue page's tree rows",
  "a target's name, on the new issue page's Dashboard",
  "the spec filter",
  "a decision's Change",
  "the new issue page's Verification filter",
  "the new issue page's Plan filter",
  "the new issue page's threads, into a record",
  "the new issue page's History",
  "a broadcast's page",
  "the priorities page",
  "an approval in the Inbox",
  "the architecture page's issues outside the model",
  "the issue header's Components line and Referenced by",
  "today's Dashboard tab",
  "today's Plan tab",
  "today's Verification tab",
  "today's Artifacts tab",
  "an issue artifact's page",
  "a document's current version",
  "an agent's artifact page",
  "the live agent page (stored messages and replies)",
  "today's Steps tab",
  "today's Children tab",
  "today's Collaborators tab",
  "a project's documents list, into a document's reviews",
  "a project's issues board, into an issue preview",
  "a person's page",
  "the agent workspace",
  "the Machines page",
  "a machine's page",
  "a project's page",
  "the machine login page",
  "the Settings page",
  "the Delivery timeline",
  "the Pipeline page",
  "the unsent edits page",
  "an unsent document's edits",
  "the not-found page",
] as const;

export type StoredTextSurface = (typeof storedTextSurfaces)[number];

/** What the parse counter does with one route or view. */
export interface PageEntry {
  /** The surfaces that walk it, in walk order; none where it is excluded whole. */
  readonly surfaces: readonly StoredTextSurface[];
  /** Set where it draws no stored text: no `MarkdownBody`, `MarkdownPreview`, `PlainText` or
   *  `RowText` mounts under its page. Its one surface walks it all the same. */
  readonly drawsNoStoredText?: true;
  /** What of it no surface walks, and why. */
  readonly excluded?: string;
}

/** The views of today's issue page that are no tab of `ISSUE_TABS`: an artifact's page,
 *  `/issues/KEY/artifacts/<slug>`. */
export const todayIssuePageOtherViews = ["artifact"] as const;

/** Today's issue page, by each of its tabs (`ISSUE_TABS` in `web/src/features/refs/page-routes.ts`,
 *  each opened at `/issues/KEY/<tab>`; `spec` is also the issue's own address) and its other
 *  views. */
export const todayIssuePageViews = {
  activity: { surfaces: ["the activity feed"] },
  artifact: { surfaces: ["an issue artifact's page"] },
  artifacts: { surfaces: ["today's Artifacts tab"] },
  children: { surfaces: ["today's Children tab"] },
  collaborators: { surfaces: ["today's Collaborators tab"] },
  // Conversation at its own address and at a comment's, `/issues/KEY/comments/<id>`, which
  // today's page opens in Conversation.
  conversation: { surfaces: ["a reference preview", "a block reference's card"] },
  dashboard: { surfaces: ["today's Dashboard tab"] },
  decisions: { surfaces: ["the decisions panel"] },
  plan: { surfaces: ["today's Plan tab"] },
  // The issue's own address opens the Spec tab.
  spec: {
    surfaces: ["the issue page", "the issue header's Components line and Referenced by"],
  },
  steps: { surfaces: ["today's Steps tab"] },
  verification: { surfaces: ["today's Verification tab"] },
} as const satisfies Readonly<
  Record<IssueTab | (typeof todayIssuePageOtherViews)[number], PageEntry>
>;

/** The views of the new issue page that are no view of `ROUTE_PRESETS`: the issue's own address
 *  (`issue`), which opens Dashboard where it names no node and no words filter, a thread's record
 *  (`threads/:record`, `/issues/KEY/threads/<id>`) and History (`activity`,
 *  `/issues/KEY/activity`). */
export const newIssuePageOtherViews = ["issue", "threads/:record", "activity"] as const;

/** The new issue page (`?issue_page=new`), by each view of `ROUTE_PRESETS`, each opened at
 *  `/issues/KEY/<view>` and each a `Preset` (`web/src/features/issue-page/page-words.ts`), and
 *  its other views. */
export const newIssuePageViews = {
  activity: { surfaces: ["the new issue page's History"] },
  conversation: { surfaces: ["the new issue page's tree rows"] },
  dashboard: { surfaces: ["a target's name, on the new issue page's Dashboard"] },
  decisions: { surfaces: ["a decision's Change"] },
  issue: { surfaces: ["a target's name, on the new issue page's Dashboard"] },
  plan: { surfaces: ["the new issue page's Plan filter"] },
  spec: { surfaces: ["the spec filter"] },
  threads: { surfaces: ["the new issue page's threads, into a record"] },
  "threads/:record": { surfaces: ["the new issue page's threads, into a record"] },
  verification: { surfaces: ["the new issue page's Verification filter"] },
} as const satisfies Readonly<Record<Preset | (typeof newIssuePageOtherViews)[number], PageEntry>>;

const issueViewSurfaces = new Set<StoredTextSurface>(
  [...Object.values(todayIssuePageViews), ...Object.values(newIssuePageViews)].flatMap(
    (entry) => entry.surfaces
  )
);

/** Each route of `walkRoutes`, by its path as the router writes it. */
export const storedTextRoutes = {
  "*": { drawsNoStoredText: true, surfaces: ["the not-found page"] },
  // `/answers` and `/replies` render no page of their own: the router sends each to a view of the
  // Inbox (`route-data.ts`'s `redirectTo`), Done and the Inbox's reply rows, so Done and the
  // Replies page are the Inbox's, and so is the palette the walk opens over it.
  "/": {
    surfaces: [
      "the Inbox",
      "the search palette",
      "Done",
      "the Replies page",
      "an approval in the Inbox",
    ],
  },
  "/agents": { surfaces: ["the Agents page"] },
  "/agents/:sessionId/artifacts/:slug": { surfaces: ["an agent's artifact page"] },
  "/agents/:sessionId/live": {
    excluded:
      "A live turn's streamed text frames, a frame that repeats a stored message's body " +
      "included, are the session's transcript, which Dispatch does not store, and carry no " +
      "tree; nor does the reasoning beside them (`UNTREED_ROWS`' `agent-turn-reasoning`, " +
      "web/src/features/refs/surface-lists.test.ts). The messages and replies Dispatch stores " +
      "are walked with the session's stream turned off.",
    surfaces: ["the live agent page (stored messages and replies)"],
  },
  "/agents/broadcasts": { surfaces: ["the Broadcasts page"] },
  "/agents/broadcasts/:id": { surfaces: ["a broadcast's page"] },
  "/agents/workspace": {
    excluded:
      "The streamed frames of a live turn and their reasoning, as for /agents/:sessionId/live, " +
      "whose view this route draws.",
    surfaces: ["the agent workspace"],
  },
  "/answers": { surfaces: ["Done"] },
  // It draws `InboxPage`, as `/` does (`app.tsx`; `e2e/review-routes.ts`'s `credentials` entry).
  "/credentials/*": { surfaces: ["the Inbox"] },
  "/credentials/machine": { drawsNoStoredText: true, surfaces: ["the machine login page"] },
  "/delivery": { drawsNoStoredText: true, surfaces: ["the Delivery timeline"] },
  "/issues/:key/*": {
    surfaces: storedTextSurfaces.filter((surface) => issueViewSurfaces.has(surface)),
  },
  "/machines": { drawsNoStoredText: true, surfaces: ["the Machines page"] },
  "/machines/:machine": { drawsNoStoredText: true, surfaces: ["a machine's page"] },
  "/people/:login": { surfaces: ["a person's page"] },
  "/pipeline": { drawsNoStoredText: true, surfaces: ["the Pipeline page"] },
  "/priorities": {
    excluded:
      "An opened row is an edit path: every signed-in person writes a priority's description, " +
      "and the writer's editor takes it in as Markdown " +
      "(web/src/features/priorities/priorities-columns.tsx, PriorityDescription.tsx).",
    surfaces: ["the priorities page"],
  },
  "/priorities/:id": {
    excluded:
      "An edit path: every signed-in person writes a priority's description, and the writer's " +
      "editor takes it in as Markdown (web/src/features/priorities/PriorityPage.tsx, " +
      "PriorityDescription.tsx).",
    surfaces: [],
  },
  // The bare address draws nothing of its own: it sends the reader to the project's Architecture
  // when the project has an architecture source and to its Issues otherwise
  // (`features/project/ProjectPage.tsx`), and those views are the entries below. The walk's
  // project has a source, and its Architecture with no component chosen draws no stored text.
  "/projects/:key": { drawsNoStoredText: true, surfaces: ["a project's page"] },
  "/projects/:key/architecture": {
    surfaces: [
      "a component's page",
      "the architecture page, into a component",
      "the architecture page's issues outside the model",
    ],
  },
  "/projects/:key/documents": {
    surfaces: ["a project's documents list, into a document's reviews"],
  },
  "/projects/:key/documents/:slug": {
    surfaces: ["a past version", "a document's current version"],
  },
  "/projects/:key/issues": { surfaces: ["a project's issues board, into an issue preview"] },
  "/replies": { surfaces: ["the Replies page"] },
  "/settings": { drawsNoStoredText: true, surfaces: ["the Settings page"] },
  // The edits this browser keeps and cannot send, which Dispatch has not stored: each row's text
  // is drawn as its characters (`features/kept-edits/KeptEdits.tsx`), and nothing is parsed.
  "/unsent-edits": { drawsNoStoredText: true, surfaces: ["the unsent edits page"] },
  "/unsent-edits/:artifactId": {
    drawsNoStoredText: true,
    surfaces: ["an unsent document's edits"],
  },
} as const satisfies Readonly<Record<(typeof walkRoutes)[number]["path"], PageEntry>>;
