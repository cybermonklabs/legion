import type { IssueComponents, IssueComponentsInput } from "../web/src/api/types";
import {
  createIssue,
  createPriority,
  createProject,
  getIssue,
  getPriorityHistory,
  patchIssue,
  patchPriority,
  putArchitectureSource,
  reviewArtifact,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import type {
  HeaderField,
  HeaderScenario,
  HeaderSurface,
  HeaderWrite,
} from "./foundation-state-driver";
import { tabTo } from "./foundation-tooltip-driver";
import { expect, type Locator, type Page } from "./test";

const PROJECT = "STAT";
const REPOSITORY = "legion/header-architecture";
const PULL_URL = `https://github.com/${REPOSITORY}/pull/7`;
const PULL_TITLE = "Header pull request";
const PULL_HEAD = "1111111111111111111111111111111111111111";
const REASON = "Coordination work, not a code component.";
const MODEL = {
  "api.md": "---\ntitle: API\nparent: platform\n---\nThe HTTP surface.\n",
  "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n",
  "web.md":
    "---\ntitle: Web\nparent: platform\ndepends_on: [api]\npaths: [packages/web]\n---\nThe **SPA**.\n",
};

async function github(retired: boolean): Promise<void> {
  await seedFakeGithub({
    [REPOSITORY]: {
      contents: "read",
      installation_id: 101,
      files: retired
        ? { ...MODEL, "obsolete.md": "---\ntitle: Obsolete\n---\nThe old surface.\n" }
        : MODEL,
      pull_requests: "read",
      pulls: { "7": { head_sha: PULL_HEAD, state: "open", title: PULL_TITLE } },
      check_runs: { [PULL_HEAD]: [] },
      workflow_runs: { [PULL_HEAD]: [] },
    },
  });
}

async function seedArchitecture(retired = false) {
  await createProject({ key: PROJECT, name: "Header architecture" });
  await github(retired);
  await putArchitectureSource(PROJECT, { branch: "main", repo: REPOSITORY });
  expect((await syncArchitectureSource(PROJECT, REPOSITORY)).last_error).toBeNull();
  const parent = await createIssue({ project: PROJECT, title: "Web login" });
  const child = await createIssue({ project: PROJECT, parent: parent.key, title: "Login child" });
  const shipped = await createIssue({ project: PROJECT, title: "Web shipped" });
  const contract = await createIssue({ project: PROJECT, title: "API contract" });
  const loose = await createIssue({ project: PROJECT, title: "Unassigned header work" });
  const none = await createIssue({ project: PROJECT, title: "Coordination header work" });
  await patchIssue(parent.key, { components: { ids: ["web"], mode: "explicit" } });
  await patchIssue(parent.key, { status: "in_progress" });
  await patchIssue(child.key, { external_links: [{ kind: "github_pr", url: PULL_URL }] });
  await patchIssue(shipped.key, { components: { ids: ["web"], mode: "explicit" } });
  await patchIssue(shipped.key, { status: "done" });
  await patchIssue(contract.key, { components: { ids: ["api"], mode: "explicit" } });
  await patchIssue(none.key, { components: { mode: "none", reason: REASON } });
  const retiredIssue = retired
    ? await createIssue({ project: PROJECT, title: "Retired header work" })
    : undefined;
  const retiredSibling = retired
    ? await createIssue({ project: PROJECT, title: "Remaining retired work" })
    : undefined;
  const retiredLast = retired
    ? await createIssue({ project: PROJECT, title: "Last retired work" })
    : undefined;
  if (retiredIssue !== undefined) {
    await patchIssue(retiredIssue.key, { components: { ids: ["obsolete"], mode: "explicit" } });
    if (retiredSibling === undefined) throw new Error("The retired seed has no successor");
    await patchIssue(retiredSibling.key, {
      components: { ids: ["obsolete"], mode: "explicit" },
    });
    if (retiredLast === undefined) throw new Error("The retired seed has no final survivor");
    await patchIssue(retiredLast.key, { components: { ids: ["obsolete"], mode: "explicit" } });
    await github(false);
    expect((await syncArchitectureSource(PROJECT, REPOSITORY)).last_error).toBeNull();
  }
  return {
    child: await getIssue(child.key),
    loose,
    none,
    retiredIssue,
    retiredSibling,
    retiredLast,
    shipped,
  };
}

function rowHeader(root: Locator): Locator {
  return root.locator(":scope > .design-row-frame > .design-row");
}

function issueFields(header: Locator, key: string, title: string): readonly HeaderField[] {
  return [
    {
      id: "issue",
      place: "issue",
      locator: header.getByRole("link", { name: `${key} · ${title}`, exact: true }),
      expected: `${key} · ${title}`,
    },
  ];
}

async function pickWeb(page: Page, trigger: Locator): Promise<void> {
  await tabTo(page, trigger, "Attachment row: open the component picker");
  await page.keyboard.press("Enter");
  const search = page.getByRole("combobox", { name: "Search components" });
  await expect(search).toBeVisible();
  await expect(search).toBeFocused();
  await search.fill("web");
  const option = page.getByRole("option", { name: "web · Web", exact: true });
  await expect(option).toHaveAttribute("aria-selected", "false");
  await search.press("Enter");
  await expect(option).toHaveAttribute("aria-selected", "true");
  await search.press("Escape");
}

function attachmentWrite({
  root,
  key,
  start,
  pending,
  original,
  saved,
  successor,
  successorKey,
  surfaceId,
  input,
}: {
  root: Locator;
  key: string;
  start: () => Promise<void>;
  pending: (value: boolean) => void;
  original: IssueComponents;
  saved: IssueComponents;
  successor: Locator;
  successorKey: string;
  surfaceId: string;
  input: IssueComponentsInput;
}): HeaderWrite {
  const page = root.page();
  const surface = page.getByTestId(surfaceId);
  const link = page.getByRole("link", { name: new RegExp(`^${key} ·`, "u") });
  return {
    completion: "removed",
    retryGate: { lost: "real-response" },
    subject: {
      id: key, surface: { id: `Architecture/${surfaceId}`, root: surface },
      cards: surface.getByRole("listitem").filter({ has: page.locator(`a[href="/issues/${key}"]`) }),
      identity: { locator: link, attribute: "href", expected: `/issues/${key}` },
    },
    request: { path: `/api/v1/issues/${key}`, route: /\/api\/v1\/issues\/[^/?]+(?:\?.*)?$/u, body: { components: input } },
    pattern: `**/api/v1/issues/${key}`,
    method: "PATCH",
    start,
    pending: async () => {
      pending(true);
      await expect(root.getByRole("status")).toHaveText("Saving…");
      await expect(root.getByRole("button")).toHaveCount(0);
    },
    failed: async () => {
      pending(false);
      await expect(root.getByRole("alert")).toHaveText("foundation header write refused");
      await expect.poll(() => getIssue(key).then((issue) => issue.components)).toEqual(original);
      await expect(root.getByRole("link", { name: new RegExp(`^${key} ·`, "u") })).toBeFocused();
    },
    retry: start,
    readback: {
      path: `/api/v1/issues/${key}`,
      select: (body) => {
        if (body === null || typeof body !== "object" || !("components" in body)) {
          throw new Error("Attachment domain readback has no components");
        }
        return body.components;
      },
      expected: saved,
    },
    focus: {
      owned: { target: successor },
      lost: {
        target: page.locator("body"), movedTarget: successor,
        movePending: () => tabTo(page, successor, "Attachment row: leave while retry is pending"),
        afterMovePending: async () => {
          await patchIssue(successorKey, { components: input });
          await expect(successor.locator("xpath=ancestor::li[1]")).toHaveCount(0);
          await expect(page.locator("body")).toBeFocused();
        },
      },
    },
  };
}

export const scenarios: readonly HeaderScenario[] = [
  {
    key: "features/architecture/ArchitecturePage.tsx::ComponentRow",
    baseKeys: [],
    async mount(page) {
      await seedArchitecture();
      await page.goto(`/projects/${PROJECT}/architecture`);
      const root = page.locator('[data-component-row="platform"]');
      const header = root.locator(".design-row");
      const title = root.getByRole("link", { name: "Platform", exact: true });
      const firstControl = root.getByRole("link", { name: "Open the components inside Platform" });
      await expect(title).toHaveAttribute("href", `/projects/${PROJECT}/architecture?component=platform`);
      await expect(firstControl).toHaveAttribute("href", `/projects/${PROJECT}/architecture?component=platform`);
      return {
        root,
        header,
        title,
        firstControl,
        fields: [
          { id: "open-components", place: "actions", locator: firstControl, expected: "" },
          { id: "title", place: "issue", locator: title, expected: "Platform" },
          {
            id: "completion",
            place: "status",
            locator: header.getByText("1/4 issues done", { exact: true }),
            expected: "1/4 issues done",
          },
        ],
        exercise: async () => {
          await tabTo(page, firstControl, "ComponentRow: open the component's children");
          await page.keyboard.press("Enter");
          await expect(page.getByTestId("component-details").getByRole("heading", { name: "Platform", exact: true })).toBeVisible();
          await expect(page.locator('[data-component-row="web"]')).toBeVisible();
        },
      };
    },
  },
  {
    key: "features/architecture/AttachmentLists.tsx::RowHead",
    baseKeys: [],
    async mount(page) {
      const { loose } = await seedArchitecture();
      await page.goto(`/projects/${PROJECT}/architecture?view=unassigned`);
      const root = page.getByTestId(`attachment-${loose.key}`);
      const header = rowHeader(root);
      const title = root.getByRole("link", { name: `${loose.key} · ${loose.title}`, exact: true });
      await expect(title).toHaveAttribute("href", `/issues/${loose.key}`);
      return {
        root,
        header,
        title,
        firstControl: title,
        fields: [
          ...issueFields(header, loose.key, loose.title),
          {
            id: "status",
            place: "status",
            locator: header.getByText("Triage", { exact: true }),
            expected: "TRIAGE",
          },
        ],
      };
    },
  },
  {
    key: "features/architecture/AttachmentLists.tsx::UnassignedRow",
    completion: { mode: "removed", anchor: "features/architecture/AttachmentLists.tsx::UnassignedRow" },
    baseKeys: [],
    async mount(page) {
      const { loose } = await seedArchitecture();
      const remaining = await createIssue({
        project: PROJECT,
        title: "Remaining unassigned work",
      });
      await createIssue({ project: PROJECT, title: "Last unassigned work" });
      const successor = page.getByTestId(`attachment-${remaining.key}`).getByRole("link", {
        name: `${remaining.key} · ${remaining.title}`,
        exact: true,
      });
      await page.goto(`/projects/${PROJECT}/architecture?view=unassigned`);
      const root = page.getByTestId(`attachment-${loose.key}`);
      const header = rowHeader(root);
      const title = root.getByRole("link", { name: `${loose.key} · ${loose.title}`, exact: true });
      const attach = root.getByRole("button", { name: `Attach ${loose.key} to components` });
      const reason = root.getByRole("button", { name: "Not architectural…", exact: true });
      let pending = false;
      await tabTo(page, reason, "UnassignedRow: disclose the reason form");
      await page.keyboard.press("Enter");
      await expect(reason).toHaveAttribute("aria-expanded", "true");
      await expect(
        root.getByRole("textbox", { name: `Why ${loose.key} is not architectural` })
      ).toHaveValue("");
      await tabTo(page, reason, "UnassignedRow: close the reason form");
      await page.keyboard.press("Enter");
      await expect(reason).toHaveAttribute("aria-expanded", "false");
      await expect(attach).toBeVisible();
      await expect(title).toHaveAttribute("href", `/issues/${loose.key}`);
      return {
        root,
        header,
        title,
        firstControl: title,
        fields: [
          ...issueFields(header, loose.key, loose.title),
          {
            id: "status",
            place: "status",
            locator: header.locator('[data-row-part="status"]'),
            get expected() { return pending ? "TRIAGE Saving…" : "TRIAGE"; },
          },
          {
            id: "attachment-controls",
            place: "actions",
            locator: header.locator('[data-row-part="actions"]'),
            get expected() { return pending ? "" : "Attach to… Not architectural…"; },
          },
        ],
        write: attachmentWrite({
          root,
          key: loose.key,
          start: () => pickWeb(page, attach),
          pending: (value) => { pending = value; },
          original: { mode: "inherit", ids: [], unknown: [], inherited_from: null, reason: null },
          saved: { mode: "explicit", ids: ["web"], unknown: [], inherited_from: null, reason: null },
          successor,
          successorKey: remaining.key, surfaceId: "unassigned-list",
          input: { mode: "explicit", ids: ["web"] },
        }),
      };
    },
  },
  {
    key: "features/architecture/AttachmentLists.tsx::NotArchitecturalRow",
    completion: { mode: "removed", anchor: "features/architecture/AttachmentLists.tsx::NotArchitecturalRow" },
    baseKeys: [],
    async mount(page) {
      const { none } = await seedArchitecture();
      const remaining = await createIssue({
        project: PROJECT,
        title: "Remaining coordination work",
      });
      await patchIssue(remaining.key, {
        components: { mode: "none", reason: "This work coordinates people." },
      });
      const last = await createIssue({ project: PROJECT, title: "Last coordination work" });
      await patchIssue(last.key, { components: { mode: "none", reason: "This work coordinates people too." } });
      const successor = page.getByTestId(`attachment-${remaining.key}`).getByRole("link", {
        name: `${remaining.key} · ${remaining.title}`,
        exact: true,
      });
      await page.goto(`/projects/${PROJECT}/architecture?view=none`);
      const root = page.getByTestId(`attachment-${none.key}`);
      const header = rowHeader(root);
      const title = root.getByRole("link", { name: `${none.key} · ${none.title}`, exact: true });
      const reconsider = root.getByRole("button", { name: "Reconsider", exact: true });
      let pending = false;
      await expect(title).toHaveAttribute("href", `/issues/${none.key}`);
      await expect(reconsider).toBeVisible();
      return {
        root,
        header,
        title,
        firstControl: title,
        fields: [
          ...issueFields(header, none.key, none.title),
          {
            id: "status",
            place: "status",
            locator: header.locator('[data-row-part="status"]'),
            get expected() { return pending ? "TRIAGE Saving…" : "TRIAGE"; },
          },
          {
            id: "reconsider",
            place: "actions",
            locator: header.locator('[data-row-part="actions"]'),
            get expected() { return pending ? "" : "Reconsider"; },
          },
          { id: "reason", place: "content", locator: root.getByText(REASON, { exact: true }), expected: REASON },
        ],
        write: attachmentWrite({
          root,
          key: none.key,
          start: async () => {
            await tabTo(page, reconsider, "NotArchitecturalRow: reconsider the issue");
            await page.keyboard.press("Enter");
          },
          pending: (value) => { pending = value; },
          original: { mode: "none", ids: [], unknown: [], inherited_from: null, reason: REASON },
          saved: { mode: "inherit", ids: [], unknown: [], inherited_from: null, reason: null },
          successor,
          successorKey: remaining.key, surfaceId: "not-architectural-list",
          input: { mode: "inherit" },
        }),
      };
    },
  },
  {
    key: "features/architecture/AttachmentLists.tsx::RetiredRow",
    completion: { mode: "removed", anchor: "features/architecture/AttachmentLists.tsx::RetiredRow" },
    baseKeys: [],
    async mount(page) {
      const { retiredIssue, retiredSibling } = await seedArchitecture(true);
      if (retiredIssue === undefined || retiredSibling === undefined) {
        throw new Error("The architecture seed has no retired attachment and successor");
      }
      const successor = page.getByTestId(`attachment-${retiredSibling.key}`).getByRole("link", {
        name: `${retiredSibling.key} · ${retiredSibling.title}`,
        exact: true,
      });
      await page.goto(`/projects/${PROJECT}/architecture?view=retired`);
      const root = page.getByTestId(`attachment-${retiredIssue.key}`);
      const header = rowHeader(root);
      const title = root.getByRole("link", { name: `${retiredIssue.key} · ${retiredIssue.title}`, exact: true });
      const attach = root.getByRole("button", { name: `Re-attach ${retiredIssue.key} to components` });
      let pending = false;
      await expect(title).toHaveAttribute("href", `/issues/${retiredIssue.key}`);
      await expect(root.getByText("retired: obsolete", { exact: true })).toBeVisible();
      return {
        root,
        header,
        title,
        firstControl: title,
        fields: [
          ...issueFields(header, retiredIssue.key, retiredIssue.title),
          {
            id: "status",
            place: "status",
            locator: header.locator('[data-row-part="status"]'),
            get expected() { return pending ? "TRIAGE retired: obsolete Saving…" : "TRIAGE retired: obsolete"; },
          },
          {
            id: "reattach",
            place: "actions",
            locator: header.locator('[data-row-part="actions"]'),
            get expected() { return pending ? "" : "Re-attach to…"; },
          },
        ],
        write: attachmentWrite({
          root,
          key: retiredIssue.key,
          start: () => pickWeb(page, attach),
          pending: (value) => { pending = value; },
          original: { mode: "explicit", ids: [], unknown: ["obsolete"], inherited_from: null, reason: null },
          saved: { mode: "explicit", ids: ["web"], unknown: [], inherited_from: null, reason: null },
          successor,
          successorKey: retiredSibling.key, surfaceId: "retired-list",
          input: { mode: "explicit", ids: ["web"] },
        }),
      };
    },
  },
  {
    key: "features/architecture/ComponentDetails.tsx::ComponentDetails",
    baseKeys: [],
    async mount(page) {
      const { child, shipped } = await seedArchitecture();
      await page.goto(`/projects/${PROJECT}/architecture?component=web`);
      const root = page.getByTestId("component-details");
      const header = rowHeader(root).first();
      const title = root.getByRole("heading", { name: "Web", exact: true, level: 2 });
      const done = root.getByRole("button", { name: "Show 1 done", exact: true });
      await tabTo(page, done, "ComponentDetails: disclose completed work");
      await page.keyboard.press("Enter");
      await expect(root.getByRole("button", { name: "Hide 1 done", exact: true })).toHaveAttribute("aria-expanded", "true");
      const firstControl = root.getByRole("button", { name: `Expand children of ${child.key}` });
      const dependency = root.getByRole("link", { name: "API", exact: true });
      await expect(dependency).toHaveAttribute("href", `/projects/${PROJECT}/architecture?component=api`);
      return {
        root,
        header,
        title,
        firstControl,
        fields: [
          { id: "title", place: "issue", locator: title, expected: "Web" },
          { id: "component-id", place: "issue", locator: header.locator("code"), expected: "web" },
          { id: "completion", place: "status", locator: header.locator('[data-row-part="status"]'), expected: "1/3 issues done" },
          {
            id: "prose",
            place: "content",
            locator: root.locator(".dispatch-markdown p").filter({ hasText: "The SPA." }),
            expected: "The SPA.",
          },
          { id: "repository", place: "content", locator: root.locator("dd code").filter({ hasText: REPOSITORY }), expected: REPOSITORY },
          { id: "paths", place: "content", locator: root.getByText("packages/web", { exact: true }), expected: "packages/web" },
          { id: "dependency", place: "content", locator: dependency, expected: "API" },
          { id: "done-work", place: "content", locator: root.getByTestId(`work-${shipped.key}`).getByRole("link", { name: `${shipped.key} · ${shipped.title}`, exact: true }), expected: `${shipped.key} · ${shipped.title}` },
        ],
      };
    },
  },
  {
    key: "features/architecture/ComponentDetails.tsx::WorkRow",
    baseKeys: [],
    async mount(page) {
      const { child } = await seedArchitecture();
      await page.clock.setFixedTime(new Date(new Date(child.updated_at).getTime() + 5_000));
      await page.goto(`/projects/${PROJECT}/architecture?component=web`);
      const root = page.getByTestId(`work-${child.key}`);
      const header = rowHeader(root);
      const title = root.getByRole("link", { name: `${child.key} · ${child.title}`, exact: true });
      const toggle = root.getByRole("button", { name: new RegExp(`^(?:Expand|Collapse) children of ${child.key}$`, "u") });
      await tabTo(page, toggle, "WorkRow: disclose the issue's children");
      await page.keyboard.press("Enter");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(root.getByText("No child issues.", { exact: true })).toBeVisible();
      const pull = root.locator(`a[href="${PULL_URL}"]`);
      await expect(pull).toContainText("checks: success");
      await expect(title).toHaveAttribute("href", `/issues/${child.key}`);
      await expect(header.locator("time")).toHaveAttribute("datetime", child.updated_at);
      await expect(header.locator("time")).toHaveAttribute("tabindex", "0");
      return {
        root,
        header,
        title,
        firstControl: toggle,
        fields: [
          { id: "children-toggle", place: "actions", locator: toggle, expected: "" },
          ...issueFields(header, child.key, child.title),
          { id: "status", place: "status", locator: header.getByText("Triage", { exact: true }), expected: "TRIAGE" },
          { id: "updated-at", place: "time", locator: header.locator("time"), expected: "just now" },
          {
            id: "pull-request",
            place: "content",
            locator: pull,
            expected: `#7 ${PULL_TITLE} open checks: success`,
          },
          { id: "attachment", place: "content", locator: header.getByText("inherited", { exact: true }), expected: "inherited" },
          { id: "children", place: "content", locator: root.getByText("No child issues.", { exact: true }), expected: "No child issues." },
        ],
        aliases: { [child.updated_at]: "{work-updated-at}" },
        exercise: async () => {
          await page.reload();
          await expect(toggle).toHaveAttribute("aria-expanded", "true");
          await expect(root.getByText("No child issues.", { exact: true })).toBeVisible();
        },
      };
    },
  },
  {
    key: "features/doc/ApprovalChip.tsx::ReviewHeading",
    baseKeys: ["features/doc/ApprovalChip.tsx::ReviewsDialog"],
    async mount(page, _width, mode) {
      await createProject({ key: PROJECT, name: "Header approval" });
      const issue = await createIssue({ project: PROJECT, title: "Header review", spec: "The header stays readable." });
      const review = await reviewArtifact(issue.primary_artifact_id, { state: "approved" }, { login: "alice" });
      expect(review.version).toBe(1);
      await page.clock.setFixedTime(new Date(new Date(review.created_at).getTime() + 5_000));
      await page.goto(`/issues/${issue.key}`);
      const chip = page.getByTestId("issue-state").getByRole("button", { name: "Approved v1", exact: true });
      await tabTo(page, chip, "ReviewHeading: open the Reviews dialog");
      await page.keyboard.press("Enter");
      const dialog = page.getByRole("dialog", { name: "Reviews", exact: true });
      const root = dialog.getByRole("listitem");
      await expect(root).toHaveCount(1);
      await expect(root).toContainText("approved v1");
      const legacy = root.locator(":scope > p");
      const base: HeaderSurface = {
        root,
        header: legacy,
        title: legacy,
        firstControl: null,
        fields: [
          { id: "reviewer", place: "who", locator: legacy, text: { ownRange: { raw: "alice approved v1 · ", start: 0, end: 5 } }, expected: "alice" },
          { id: "review", place: "status", locator: legacy, text: { ownRange: { raw: "alice approved v1 · ", start: 6, end: 19 } }, expected: "approved v1 ·" },
          {
            id: "created-at",
            place: "time",
            locator: legacy.locator("time"),
            expected: "just now",
          },
        ],
      };
      const aliases = { [review.created_at]: "{review-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(".design-card-header");
      const time = header.locator("time");
      await expect(time).toHaveAttribute("datetime", review.created_at);
      await expect(time).toHaveAttribute("tabindex", "0");
      return {
        root,
        header,
        title: header.locator('[data-place="who"]'),
        firstControl: time,
        fields: [
          { id: "reviewer", place: "who", locator: header.locator('[data-place="who"]'), expected: "alice" },
          { id: "created-at", place: "time", locator: time, expected: "just now" },
          { id: "review", place: "status", locator: header.locator('[data-status-subplace="record"]'), expected: "approved v1 ·" },
        ],
        base,
        aliases,
        exercise: async () => {
          await tabTo(page, time, "ReviewHeading: reach the review's instant");
          await expect(time).toBeFocused();
          await expect(page.getByRole("tooltip")).toBeVisible();
          await page.keyboard.press("Escape");
          await expect(page.getByRole("tooltip")).toHaveCount(0);
          await expect(dialog).toBeVisible();
          await page.keyboard.press("Escape");
          await expect(dialog).toHaveCount(0);
          await expect(chip).toBeFocused();
        },
      };
    },
  },
  {
    key: "features/priorities/PriorityMargin.tsx::PriorityHistory",
    baseKeys: ["features/priorities/PriorityMargin.tsx::PriorityHistory"],
    async mount(page, _width, mode) {
      const priority = await createPriority({ title: "Header history seed", owner: "alice" });
      const title = "Hold header positions";
      await patchPriority(priority.id, { title }, { login: "bob" });
      const act = (await getPriorityHistory(priority.id)).find((entry) => entry.field === "title" && entry.value === title);
      if (act === undefined) throw new Error("The priority seed has no title act");
      expect(act.actor).toMatchObject({ kind: "user", id: "bob" });
      await page.clock.setFixedTime(new Date(act.at));
      await page.goto(`/priorities/${priority.id}`);
      const words = `wrote the title “${title}”`;
      const margin = page.getByRole("complementary", { name: "Margin", exact: true });
      const root = margin.getByRole("listitem").filter({ has: page.getByText(words, { exact: true }) });
      await root.scrollIntoViewIfNeeded();
      await expect(root).toHaveCount(1);
      const action = root.getByText(words, { exact: true });
      const time = root.locator("time");
      const byline = time.locator("..");
      const fields: readonly HeaderField[] = [
        {
          id: "day",
          place: "content",
          locator: root.locator(":scope > p").first(),
          expected: "TODAY",
        },
        { id: "actor", place: "who", locator: byline, text: "own", expected: "bob ·" },
        { id: "at", place: "time", locator: time, expected: "just now" },
        { id: "act", place: "content", locator: action, expected: words },
      ];
      const base: HeaderSurface = { root, header: byline, title: action, firstControl: null, fields };
      const aliases = { [act.at]: "{priority-act-at}" };
      if (mode === "base") return { ...base, base, aliases };
      await expect(time).toHaveAttribute("datetime", act.at);
      await expect(time).toHaveAttribute("tabindex", "0");
      return {
        root,
        header: root.locator(":scope > .design-row-frame > .design-row"),
        title: action,
        firstControl: time,
        fields,
        base,
        aliases,
        exercise: async () => {
          await tabTo(page, time, "PriorityHistory: reach the act's instant");
          await expect(time).toBeFocused();
        },
      };
    },
  },
];
