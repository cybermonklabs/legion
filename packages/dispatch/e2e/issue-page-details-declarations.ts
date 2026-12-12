import type { DispatchEvent } from "../web/src/api/types";
import { handoffRows } from "../web/src/features/issue-page/handoff-rows";
import type { ActHeldRead, ActPaint } from "./act-timing";
import type { WholeIssueSeed } from "./issue-layout-seed";
import type { DetailsDeclaration, DetailsResource } from "./issue-page-details-ack";

/** The history's post-write filter, declared here without loading the page's React renderer. */
const DETAILS_HISTORY_EXCLUDED_TYPES = [
  "comment.answered",
  "comment.created",
  "comment.deleted",
  "comment.edited",
  "message.accepted",
  "message.answered",
  "message.created",
  "message.deleted",
  "message.edited",
].join(",");

/** seedWholeIssue reads limit=1 without an order, so the route's ascending sequence selects
 * issue.created. A different event needs an explicit declaration, never guessed actor text. */
function pinnedEventWords(event: DispatchEvent): string {
  if (event.type !== "issue.created")
    throw new Error(`Unsupported retained pin event type: ${event.type} (${event.id})`);
  return "Issue created";
}

/** An existing browser response, retained without another request or a routed answer. */
export interface DetailsAnswer {
  readonly path: string;
  readonly status: number;
  readonly body: unknown;
  readonly failure?: string;
}

/** Fix every target before input. The only conditional choice is whether a recorded batch
 * requests its already-declared handoff ID; mode, words and selector never depend on a paint. */
export function declareDetailsOpening(
  seed: WholeIssueSeed,
  answers: readonly DetailsAnswer[],
  resources: readonly DetailsResource[]
): DetailsDeclaration {
  const prepressBodyErrors = detailsBodyErrors(seed, answers);
  if (prepressBodyErrors.length > 0) throw new Error(prepressBodyErrors.join("\n"));
  const issue = `/api/v1/issues/${seed.key}`;
  const log = `${issue}/events?exclude_types=${encodeURIComponent(DETAILS_HISTORY_EXCLUDED_TYPES)}&limit=200&order=desc`;
  const steps = `${issue}/steps`;
  const handoffs = `${issue}/handoffs`;
  const blocks = `/api/v1/references?kind=blocked_by&to=dispatch%3A%2F%2F${seed.key}`;
  const pull = `/api/github/rest/repos/${seed.repository}/pulls/11`;
  const pin = `${issue}/events?ids=${seed.pinnedEventId}`;
  const history = [
    log,
    steps,
    handoffs,
    `${issue}/comments`,
    `${issue}/messages`,
    `${issue}/asks?state=all`,
  ];
  const heldReads: ActHeldRead[] = [];
  for (const [index, answer] of answers.entries()) {
    if (answer.status < 200 || answer.status >= 300 || answer.failure !== undefined) continue;
    const candidates = resources.filter(
      (entry) => entry.path === answer.path && entry.responseEnd > 0 && entry.initiator === "fetch"
    );
    // Finished-response order is not send order. Never join repeated prepress occurrences by
    // URL alone and pretend that the last native entry belongs to an arbitrary response.
    if (
      candidates.length !== 1 ||
      answers.filter((entry) => entry.path === answer.path).length !== 1
    )
      continue;
    const resource = candidates[0];
    if (resource === undefined) continue;
    heldReads.push({
      path: answer.path,
      startTime: resource.startTime,
      responseEnd: resource.responseEnd,
      provenance: `prepress browser GET response ${index}, status ${answer.status}`,
    });
  }
  // Plan's existing whole comments/messages/asks reads must really have answered. Their URLs
  // do not excuse any later occurrence sent by Details.
  for (const path of history.slice(3)) {
    if (!heldReads.some((entry) => entry.path === path))
      throw new Error(
        `The unchanged Plan view has no unambiguous prepress response/resource provenance: ${path}`
      );
  }
  const paints: ActPaint[] = [
    {
      id: "blocks:empty",
      mode: "element",
      text: "None",
      reads: [blocks],
      selector:
        '[data-margin-section="development"] > div > div:nth-child(8) > div:last-child > span',
    },
    {
      id: "github:repository",
      mode: "element",
      text: `${seed.repository}#11`,
      reads: [pull],
      selector: `[data-margin-section="development"] a[href="https://github.com/${seed.repository}/pull/11"] > span:first-child`,
    },
    {
      id: "github:unavailable",
      mode: "element",
      text: "Details are unavailable for this repository.",
      reads: [pull],
      selector: `[data-margin-section="development"] a[href="https://github.com/${seed.repository}/pull/11"] > span:nth-child(2)`,
    },
  ];
  for (const [id, text] of [
    ["created", "created the issue"],
    ["properties", "updated the issue"],
    ["claim", "claimed the issue"],
    ["verification", "added verification.md"],
    ["plan-document", "added plan.md"],
    ["notes", "added notes.md"],
    ["background", "added background.md"],
  ] as const)
    paints.push({
      id: `history:${id}`,
      mode: "element",
      text,
      reads: history,
      selector: '[data-testid="issue-history"] [data-history-entry^="event:"] [data-node-words]',
    });
  paints.push({
    id: "history:upload",
    mode: "element",
    text: "shot.png",
    reads: history,
    selector:
      '[data-testid="issue-history"] [data-history-uploads] [data-history-entry^="file:"] > span:first-child',
  });
  for (const handoff of seed.handoffs) {
    paints.push({
      id: `history:handoff:${handoff.id}`,
      mode: "element",
      reads: history,
      text: `recorded the ${handoff.phase} handoff, version ${handoff.version}`,
      selector: `[data-testid="issue-history"] [data-handoff-line="${handoff.id}"]`,
    });
    const rows = handoffRows(handoff.body);
    if (rows === undefined || rows.some((row) => row.shape === "json" || row.entry !== undefined))
      throw new Error(`The unchanged fixture has an undeclarable handoff body: ${handoff.id}`);
    const heldBody = answers.find((answer) => {
      if (!heldReads.some((read) => read.path === answer.path)) return false;
      const url = new URL(answer.path, "http://act.invalid");
      return (
        url.pathname === `${issue}/handoffs/bodies` &&
        (url.searchParams.get("ids") ?? "").split(",").includes(handoff.id)
      );
    });
    for (const row of rows) {
      if (row.shape === "json")
        throw new Error(`Undeclared structured handoff field: ${row.field}`);
      paints.push({
        id: `body:${handoff.id}:${row.path}`,
        mode: "element",
        text: row.text,
        selector: `[data-history-entry="handoff:${handoff.id}"] [data-handoff-field="${row.field}"] dd`,
        reads: heldBody === undefined ? [] : [heldBody.path],
        batch: { rule: "handoff-bodies", member: handoff.id },
      });
    }
  }
  const pinRead = heldReads.some((read) => read.path === pin) ? pin : log;
  const pinWords = pinnedEventWords(seed.pinnedEvent);
  paints.push({
    id: `pin:${seed.pinnedEventId}`,
    mode: "element",
    text: pinWords,
    reads: [pinRead],
    selector: `[data-testid="issue-pins"] [data-pin="event:${seed.pinnedEventId}"] > span:first-child`,
  });
  return {
    stepsPath: steps,
    arm: {
      input: '[data-testid="issue-details-control"]',
      scope: '[data-testid="desktop-margin-shell"]',
      reads: [...history, blocks, pull, ...(pinRead === pin ? [pin] : [])],
      heldReads,
      chainedReads:
        pinRead === pin && !heldReads.some((read) => read.path === pin)
          ? [{ path: pin, after: [log] }]
          : [],
      batches: [
        {
          id: "handoff-bodies",
          pathname: `${issue}/handoffs/bodies`,
          members: seed.handoffs.map(({ id }) => id),
        },
      ],
      paints: paints.map((paint) => ({
        ...paint,
        elementProvenance: "inserted-after-click" as const,
      })),
    },
  };
}

/** Every returned field must equal a body fixed before input. A heading, an omitted field,
 * unknown ID or unreadable body cannot stand in for the requested body. */
export function detailsBodyErrors(
  seed: {
    readonly key: string;
    readonly handoffs: readonly { readonly id: string; readonly body: string }[];
  },
  answers: readonly DetailsAnswer[]
): string[] {
  const errors: string[] = [];
  for (const answer of answers) {
    const url = new URL(answer.path, "http://act.invalid");
    if (url.pathname !== `/api/v1/issues/${seed.key}/handoffs/bodies`) continue;
    const ids = (url.searchParams.get("ids") ?? "").split(",");
    const payload = answer.body;
    if (
      answer.failure ||
      answer.status < 200 ||
      answer.status >= 300 ||
      typeof payload !== "object" ||
      payload === null ||
      !("bodies" in payload) ||
      !Array.isArray(payload.bodies)
    ) {
      errors.push(`Unreadable handoff body batch: ${answer.path}`);
      continue;
    }
    const bodies: { readonly id: string; readonly body: string | null }[] = [];
    for (const value of payload.bodies as unknown[]) {
      if (
        typeof value !== "object" ||
        value === null ||
        !("id" in value) ||
        typeof value.id !== "string" ||
        !("body" in value) ||
        (value.body !== null && typeof value.body !== "string")
      ) {
        errors.push(`Unreadable returned handoff body: ${answer.path}`);
        continue;
      }
      bodies.push({ id: value.id, body: value.body });
    }
    for (const id of ids) {
      const expected = seed.handoffs.find((handoff) => handoff.id === id);
      const matches = bodies.filter((entry) => entry.id === id);
      if (expected === undefined || matches.length !== 1 || matches[0]?.body !== expected.body)
        errors.push(`Handoff body differs from its prepress declaration: ${id}: ${answer.path}`);
    }
    for (const entry of bodies) {
      if (!ids.includes(entry.id))
        errors.push(`Unrequested handoff body: ${entry.id}: ${answer.path}`);
    }
  }
  return errors;
}
