import type { Page } from "@playwright/test";

import { dispatchApi, expect, fakeEnvoy } from "../harness";

export const PROJECT = "SHOP";

export const DAEMON = {
  actor: { id: "legion-daemon:SHOP", kind: "session" },
  as: "agent",
} as const;

export const CONTROLLER = {
  actor: { id: "shop-controller", kind: "session", origin: { session_title: "SHOP controller" } },
  as: "agent",
} as const;

export type AgentRole = "architect" | "implementer";

export function agent(key: string, role: AgentRole) {
  const session = `${key.toLowerCase()}-${role}`;
  return {
    actor: { id: session, kind: "session", origin: { session_title: `${key} ${role}` } },
    as: "agent",
  } as const;
}

export interface Example {
  readonly title: string;
  readonly spec: string;
  readonly requirements: string;
  readonly design: string;
  readonly decision: { readonly id: string; readonly pick: string };
  readonly approvalSummary: string;
  readonly pullRequest: { readonly number: number; readonly url: string };
  readonly head: string;
  readonly merge: string;
  readonly acceptance: string;
}

export const SAVED_CART: Example = {
  title: "Let shoppers save their cart for later",
  spec: `# Save a cart for later

A signed-in shopper can save the cart they are building and pick it up again later, on any device.

## Acceptance criteria

- A shopper with items in their cart can save it from the cart page.
- A saved cart opens from their account on another device, with the same items and quantities.
- A saved cart untouched for 30 days is removed, and the shopper is emailed a week before.
`,
  requirements: `## Requirements

:::requirement{#r1}
A signed-in shopper saves the cart they are building, and the saved cart holds every line of it and its quantity.
:::

:::requirement{#r2}
A saved cart belongs to the shopper's account rather than to the device that saved it, so any device they sign in on opens it.
:::

:::requirement{#r3}
A saved cart nobody has touched for 30 days is removed, and the shopper is told a week before it goes.
:::
`,
  design: `## Design

Saving copies the cart's lines into a saved cart the account owns. Opening a saved cart replaces the
current cart, after asking first when the current cart has items.

:::ask{#cart-storage urgency="high" multiple="false"}
Where should a saved cart live?

I recommend Server: the second criterion needs the cart on another device, which browser storage cannot give.

- Server: one saved cart per account in the database, so any device can open it
- Browser: local storage on the device that saved it, with no schema change
:::
`,
  decision: { id: "cart-storage", pick: "Server" },
  approvalSummary:
    "Saved carts live on the server, one per account, and open on any device; a nightly job removes carts untouched for 30 days, a week after emailing the shopper.",
  pullRequest: { number: 42, url: "https://github.com/acme/storefront/pull/42" },
  head: "9c41e07",
  merge: "4b7d2a1",
  acceptance:
    "Signed off. All three acceptance criteria are met: the tester's handoff and both E2E lines prove them at 9c41e07, which the reviewer approved with no open threads. Retro and the merge follow; the tester's production check follows the merge, on the pull request.",
};

export const DELIVERY_DATE: Example = {
  title: "Show the delivery date at checkout",
  spec: `# Show the delivery date at checkout

A shopper sees when their order will arrive before they pay.

## Acceptance criteria

- Each shipping option at checkout shows the date the order would arrive.
- Choosing another shipping option shows that option's date.
`,
  requirements: `## Requirements

:::requirement{#r1}
Checkout shows a delivery date beside every shipping option, before the shopper pays.
:::

:::requirement{#r2}
Each date is the one that shipping option would deliver on, so a shopper who picks another option sees that option's date.
:::
`,
  design: `## Design

The checkout page asks for a date for every shipping option when it loads, and shows each beside its
option.

:::ask{#date-source urgency="high" multiple="false"}
Where should the delivery dates come from?

I recommend Carrier: its estimate already counts the warehouse's cut-off time and the carrier's holidays.

- Carrier: the carrier's estimate for each shipping option
- Table: business days per shipping option, kept in the store's settings
:::
`,
  decision: { id: "date-source", pick: "Carrier" },
  approvalSummary:
    "Checkout asks the carrier for each shipping option's delivery date when it loads, and shows the date beside the option.",
  pullRequest: { number: 43, url: "https://github.com/acme/storefront/pull/43" },
  head: "2f8e6c1",
  merge: "7d03b9e",
  acceptance:
    "Signed off. Both acceptance criteria are met: the tester's handoff and both E2E lines prove them at 2f8e6c1, which the reviewer approved with no open threads. Retro and the merge follow; the tester's production check follows the merge, on the pull request.",
};

export interface Tracked {
  readonly key: string;
  readonly spec: string;
}

export async function seedProject(keys: readonly string[]): Promise<void> {
  const api = await dispatchApi();
  const { setLiveSessions } = await fakeEnvoy();
  await setLiveSessions(
    keys.flatMap((key) =>
      (["architect", "implementer"] as const).map((role) => ({
        capabilities: ["aside", "btw", "steer"],
        dir: `/workspaces/${key.toLowerCase()}-${role}`,
        machine_id: "example-host-legion",
        roles: [`legion-shop-${key.toLowerCase()}-${role}`],
        session_id: `${key.toLowerCase()}-${role}`,
        title: `${key} ${role}`,
      }))
    )
  );
  await api.createProject({ key: PROJECT, name: "Storefront" });
}

export async function file(example: Example): Promise<Tracked> {
  const api = await dispatchApi();
  const issue = await api.createIssue({
    project: PROJECT,
    spec: example.spec,
    title: example.title,
  });
  return { key: issue.key, spec: issue.primary_artifact_id };
}

export async function markRequirements(issue: Tracked, example: Example): Promise<void> {
  const api = await dispatchApi();
  await api.editArtifact(issue.spec, {
    ops: [{ before: "heading:Acceptance criteria", markdown: example.requirements, op: "insert" }],
    summary: "Mark the requirements",
  });
  const marked = example.requirements.match(/^:::requirement\{/gm)?.length ?? 0;
  await expect
    .poll(async () => (await api.getIssueCoverage(issue.key)).requirements?.length ?? 0)
    .toBe(marked);
}

export async function handOver(issue: Tracked): Promise<void> {
  const api = await dispatchApi();
  await api.patchIssue(issue.key, { labels: ["legion"], priority: 1, status: "todo" });
}

export async function admit(issue: Tracked): Promise<void> {
  const api = await dispatchApi();
  await api.patchIssue(issue.key, { status: "in_progress" }, DAEMON);
  const architect = agent(issue.key, "architect");
  await api.claimIssue(issue.key, architect);
  const url = new URL(`/api/v1/issues/${issue.key}/role-holders`, api.baseUrl);
  const { fakeLegionSessionHeaders } = await import("@legion/dispatch-e2e/fake-broker-helpers");
  const headers = await fakeLegionSessionHeaders(PROJECT, DAEMON.actor.id, "PUT", url);
  await api.putIssueRoleHolders(issue.key, [{ role: "architect", session: architect.actor.id }], {
    ...DAEMON,
    headers,
  });
}

export async function writeDesign(issue: Tracked, example: Example): Promise<void> {
  const api = await dispatchApi();
  await api.editArtifact(
    issue.spec,
    { ops: [{ after: "end", markdown: example.design, op: "insert" }] },
    agent(issue.key, "architect")
  );
  await expect.poll(async () => (await api.getIssue(issue.key)).open_asks?.length ?? 0).toBe(1);
}

export async function decisionAnswered(issue: Tracked, example: Example): Promise<void> {
  const api = await dispatchApi();
  await expect
    .poll(async () => {
      const ask = (await api.listIssueAsks(issue.key)).find(
        (candidate) => candidate.block_id === example.decision.id
      );
      return { selected: ask?.answer?.selected ?? null, state: ask?.state ?? null };
    })
    .toEqual({ selected: [example.decision.pick], state: "answered" });
}

export async function answerDecision(issue: Tracked, example: Example): Promise<void> {
  const api = await dispatchApi();
  const [decision] = (await api.getIssue(issue.key)).open_asks ?? [];
  if (decision === undefined) {
    throw new Error(`journey: ${issue.key} has no open ask to answer`);
  }
  await api.answerAsk(decision.id, { expected_edited_at: null, selected: [example.decision.pick] });
  await decisionAnswered(issue, example);
}

export async function requestSpecApproval(issue: Tracked, example: Example): Promise<string> {
  const api = await dispatchApi();
  const requested = await api.requestApproval(
    issue.spec,
    { summary: example.approvalSummary },
    agent(issue.key, "architect")
  );
  if (requested.ask === null) {
    throw new Error(`journey: the approval request on ${issue.key}'s spec opened no ask`);
  }
  return requested.ask.id;
}

export async function approve(approval: string): Promise<void> {
  const api = await dispatchApi();
  const read = await api.getAsk(approval);
  await api.answerAsk(approval, {
    expected_edited_at: read.ask.edited_at ?? null,
    selected: ["Approve"],
  });
}

export async function linkPullRequest(issue: Tracked, example: Example): Promise<void> {
  const api = await dispatchApi();
  await api.patchIssue(
    issue.key,
    { external_links: [{ url: example.pullRequest.url }] },
    agent(issue.key, "implementer")
  );
}

export const PHASE_STATUSES = ["testing", "needs_review"] as const;

export async function setStatus(
  issue: Tracked,
  status: (typeof PHASE_STATUSES)[number]
): Promise<void> {
  const api = await dispatchApi();
  const architect = agent(issue.key, "architect");
  const url = new URL(`/api/v1/issues/${issue.key}`, api.baseUrl);
  const { fakeLegionSessionHeaders } = await import("@legion/dispatch-e2e/fake-broker-helpers");
  const headers = await fakeLegionSessionHeaders(PROJECT, architect.actor.id, "PATCH", url);
  await api.patchIssue(issue.key, { status }, { ...architect, headers });
}

export const statusOf = (page: Page) => page.locator("[data-issue-status]");

export async function accept(issue: Tracked, example: Example): Promise<void> {
  const api = await dispatchApi();
  await api.createComment(issue.key, { body: example.acceptance }, agent(issue.key, "architect"));
  await api.patchIssue(issue.key, { status: "retro" }, DAEMON);
}

export async function enterVerifying(issue: Tracked): Promise<void> {
  await setStatus(issue, "testing");
}

export async function closeOnChecks(issue: Tracked): Promise<void> {
  const api = await dispatchApi();
  await api.patchIssue(issue.key, { status: "done" }, DAEMON);
}

export async function finish(issue: Tracked, example: Example): Promise<void> {
  await handOver(issue);
  await admit(issue);
  await writeDesign(issue, example);
  await answerDecision(issue, example);
  await approve(await requestSpecApproval(issue, example));
  await linkPullRequest(issue, example);
  for (const status of PHASE_STATUSES) await setStatus(issue, status);
  await accept(issue, example);
  await enterVerifying(issue);
  await closeOnChecks(issue);
}

const REPORT_SPEC =
  "## Summary\n\nLegion's controller posts one message here each day: what Legion finished, what it closed without a change and why, and what is running. This issue is not work, so it carries no `legion` label and stays in icebox.\n";

export async function postDailyReport(
  finished: readonly { readonly issue: Tracked; readonly example: Example }[]
): Promise<Tracked> {
  const api = await dispatchApi();
  const report = await api.createIssue(
    { project: PROJECT, spec: REPORT_SPEC, title: "Legion daily report" },
    CONTROLLER
  );
  await api.patchIssue(report.key, { status: "icebox" }, DAEMON);
  const lines = finished.map(
    ({ issue, example }) => `- ${issue.key} ${example.title}: merged in ${example.pullRequest.url}`
  );
  await api.createMessage(
    report.key,
    {
      body: [
        `Finished:\n${lines.join("\n")}`,
        "Closed without a change: none.",
        "Running: no tree is live, no issue holds a slot, and nothing is waiting.",
        "Free slots: 4 of 4 issues. Each stays free until a person hands Legion an issue.",
      ].join("\n\n"),
    },
    CONTROLLER
  );
  return { key: report.key, spec: report.primary_artifact_id };
}
