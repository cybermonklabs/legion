import { expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { prioritiesAnswer } from "../../../__tests__/priorities-answer";
import { api } from "../../../api/client";
import type {
  ArchitectureSource,
  Issue,
  IssueCollaborators,
  IssueDetails,
} from "../../../api/types";
import { PHONE_VIEWPORT_QUERY } from "../../../hooks/useDialog";
import { COMPONENT_CHIP, componentsControlName } from "../../issue/IssueComponentsLine";
import { specArtifact } from "../../margin/margin-fixture";
import { priorityTriggerName } from "../../priorities/IssuePriorityLine";
import { GROUP_LIST_PAGE } from "../group-list-page";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { architecture } from "../shared-controls-fixture";
import { SHOW_MORE, showMoreName } from "../show-more-fixture";
import {
  detailsRow,
  drawnRow,
  issue,
  keysFrom2,
  renderDetails,
  stubIssueApi,
} from "./lists-fixture";

const LISTED = 13;

function numbered(count: number): string[] {
  return Array.from({ length: count }, (_, index) => String(index + 1).padStart(2, "0"));
}

const MANY_ENTRIES: IssueDetails = {
  ...issue,
  advances: numbered(LISTED).map((number) => ({ id: `priority-${number}`, inherited: false })),
  artifacts: [
    specArtifact,
    ...numbered(LISTED - 1).map((number) => ({
      ...specArtifact,
      id: `notes-${number}`,
      name: `notes-${number}.md`,
      primary: false,
      ref_key: `CORE-1/notes-${number}`,
      slug: `notes-${number}`,
    })),
  ],
  blocked_by: keysFrom2(LISTED),
  blocks: keysFrom2(LISTED),
  components: {
    ids: numbered(LISTED).map((number) => `panel-${number}`),
    inherited_from: null,
    mode: "explicit",
    reason: null,
    unknown: [],
  },
  external_links: [
    ...numbered(LISTED).map((number) => ({
      kind: "github_pr" as const,
      url: `https://github.com/acme/web/pull/${number}`,
    })),
    ...numbered(LISTED).map((number) => ({ url: `https://github.com/acme/web/issues/${number}` })),
  ],
  needs: keysFrom2(LISTED),
};

const MANY_PEOPLE: IssueCollaborators = {
  agents: [],
  issue_key: "CORE-1",
  legion_registry: "ok",
  people: numbered(LISTED).map((number) => ({
    kind: "user" as const,
    last_at: null,
    login: `person-${number}`,
    reasons: ["posted" as const],
  })),
};

function stubManyEntries(details: IssueDetails = MANY_ENTRIES): () => void {
  const { restore } = stubIssueApi(details);
  const stubs = [
    spyOn(api, "githubRest").mockImplementation(
      async () =>
        new Response(JSON.stringify({ state: "open", title: "Ship the web app" }), {
          headers: { "Content-Type": "application/json" },
        })
    ),
    spyOn(api, "getArchitecture").mockResolvedValue(architecture),
    spyOn(api, "getIssueCollaborators").mockResolvedValue(MANY_PEOPLE),
  ];
  return () => {
    for (const stub of stubs) stub.mockRestore();
    restore();
  };
}

function stubPhone(): () => void {
  const original = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query === PHONE_VIEWPORT_QUERY,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  return () => {
    window.matchMedia = original;
  };
}

interface GroupList {
  readonly open: (user: UserEvent) => Promise<HTMLElement>;
  readonly entries: (box: HTMLElement) => readonly Element[];
}

function rowLinks(box: HTMLElement): readonly Element[] {
  return within(box).getAllByRole("link");
}

const GROUP_LISTS: readonly (readonly [string, GroupList])[] = [
  [PROPERTY_LABELS.advances, { entries: rowLinks, open: () => drawnRow(PROPERTY_LABELS.advances) }],
  [PROPERTY_LABELS.blocks, { entries: rowLinks, open: () => drawnRow(PROPERTY_LABELS.blocks) }],
  [
    PROPERTY_LABELS.blocked_by,
    { entries: rowLinks, open: () => drawnRow(PROPERTY_LABELS.blocked_by) },
  ],
  [
    PROPERTY_LABELS.pull_request,
    { entries: rowLinks, open: () => drawnRow(PROPERTY_LABELS.pull_request) },
  ],
  [
    PROPERTY_LABELS.external_links,
    { entries: rowLinks, open: () => drawnRow(PROPERTY_LABELS.external_links) },
  ],
  [
    PROPERTY_LABELS.components,
    {
      entries: (box) =>
        [...box.querySelectorAll<HTMLElement>(COMPONENT_CHIP)].filter((chip) => !chip.hidden),
      open: () => drawnRow(PROPERTY_LABELS.components),
    },
  ],
  [
    PROPERTY_LABELS.files,
    {
      entries: rowLinks,
      open: async (user) => {
        await user.click(
          await screen.findByRole("button", { name: `${PROPERTY_LABELS.files} ${LISTED}` })
        );
        return screen.findByTestId("issue-files");
      },
    },
  ],
  [
    PROPERTY_LABELS.collaborators,
    {
      entries: (box) => within(box).getAllByRole("listitem"),
      open: async (user) => {
        const row = await drawnRow(PROPERTY_LABELS.collaborators);
        await user.click(within(row).getByRole("button"));
        return within(row).findByRole("region", { name: CONTROL_LABELS.collaborators_people });
      },
    },
  ],
];

test.each(GROUP_LISTS)(
  "%s draws ten entries, then Show more says how many are left and draws the rest",
  async (_label, list) => {
    const user = userEvent.setup();
    const restore = stubManyEntries();
    const { unmount } = renderDetails();

    try {
      const box = await list.open(user);
      await waitFor(() => expect(list.entries(box).length).toBeGreaterThan(0));
      expect(list.entries(box), "the list does not draw ten entries at first").toHaveLength(10);
      const more = within(box).getByRole("button", { name: SHOW_MORE });
      expect(more.textContent).toBe(showMoreName(LISTED - 10));

      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(list.entries(box), "Show more did not draw the rest").toHaveLength(LISTED);
      expect(more.isConnected, "Show more stayed once every entry was drawn").toBe(false);
    } finally {
      unmount();
      restore();
    }
  }
);

test.each(GROUP_LISTS)(
  "on a phone, %s draws three entries, then Show more says how many are left and draws three more",
  async (_label, list) => {
    const user = userEvent.setup();
    const restorePhone = stubPhone();
    const restore = stubManyEntries();
    const { unmount } = renderDetails();

    try {
      const box = await list.open(user);
      await waitFor(() => expect(list.entries(box).length).toBeGreaterThan(0));
      expect(list.entries(box), "the list does not draw three entries at first").toHaveLength(3);
      const more = within(box).getByRole("button", { name: SHOW_MORE });
      expect(more.textContent).toBe(showMoreName(LISTED - 3));

      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(list.entries(box), "Show more did not draw three more").toHaveLength(6);
      expect(more.textContent).toBe(showMoreName(LISTED - 6));
    } finally {
      unmount();
      restore();
      restorePhone();
    }
  }
);

test("a pull request stored as a plain link is drawn under Pull requests, and Links reads None", async () => {
  const pull = "https://github.com/acme/web/pull/7";
  const restore = stubManyEntries({ ...issue, external_links: [{ url: pull }] });
  const { unmount } = renderDetails();

  try {
    const pulls = await drawnRow(PROPERTY_LABELS.pull_request);
    await waitFor(() =>
      expect(
        pulls.querySelector(`a[href="${pull}"]`),
        "Pull requests does not draw the pull request stored as a plain link"
      ).not.toBeNull()
    );
    const links = detailsRow(PROPERTY_LABELS.external_links);
    expect(links.querySelector("a"), "Links draws the pull request too").toBeNull();
    expect(links).toHaveTextContent(CONTROL_LABELS.none);
  } finally {
    unmount();
    restore();
  }
});

test.each([
  [CONTROL_LABELS.children],
  [CONTROL_LABELS.whole_tree],
  [PROPERTY_LABELS.external_links],
])("%s with nothing in it reads None in its own row", async (label) => {
  const restore = stubManyEntries({ ...issue, children: [], external_links: [] });
  const { unmount } = renderDetails();

  try {
    await drawnRow(PROPERTY_LABELS.pull_request);
    const row = await drawnRow(label);
    expect(row.querySelector("dd")).toHaveTextContent(CONTROL_LABELS.none);
  } finally {
    unmount();
    restore();
  }
});

const ARCHITECTURE_SOURCE: ArchitectureSource = {
  branch: "main",
  components: 1,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: "3be61df5be90",
  last_error: null,
  last_sync_at: "2026-09-17T00:00:00Z",
  project: "CORE",
  repo: "legion/legion",
};

test("a component added as the eleventh is drawn at once, with the whole list and no Show more", async () => {
  const user = userEvent.setup();
  const details: IssueDetails = {
    ...issue,
    components: {
      ...MANY_ENTRIES.components,
      ids: numbered(GROUP_LIST_PAGE).map((number) => `panel-${number}`),
    },
  };
  const { patchIssue, restore } = stubIssueApi(details);
  const held = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => held.promise);
  const stubs = [
    spyOn(api, "getArchitecture").mockResolvedValue(architecture),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([ARCHITECTURE_SOURCE]),
  ];
  const { unmount } = renderDetails();

  try {
    const row = await drawnRow(PROPERTY_LABELS.components);
    const chips = () =>
      [...row.querySelectorAll<HTMLElement>(COMPONENT_CHIP)].filter((chip) => !chip.hidden);
    await waitFor(() => expect(chips()).toHaveLength(GROUP_LIST_PAGE));
    expect(
      within(row).queryByRole("button", { name: SHOW_MORE }),
      "a list of one page drew Show more"
    ).toBeNull();

    await user.click(
      await screen.findByRole("button", {
        name: componentsControlName("CORE-1", {
          components: details.components,
          saving: false,
          words: { ANSWER_LINES, CONTROL_LABELS },
        }),
      })
    );
    await user.click(
      await screen.findByRole("option", { name: "dispatch-server · Dispatch server" })
    );
    screen.getByRole("combobox", { name: "Search components" }).focus();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    await waitFor(() =>
      expect(chips(), "the added component stands behind Show more").toHaveLength(
        GROUP_LIST_PAGE + 1
      )
    );
    expect(
      within(row).queryByRole("button", { name: SHOW_MORE }),
      "Show more hides what the reader just added"
    ).toBeNull();
  } finally {
    unmount();
    for (const stub of stubs) stub.mockRestore();
    restore();
  }
});

test("a priority added as the eleventh is drawn once the issue is read again, with the whole list and no Show more", async () => {
  const user = userEvent.setup();
  const held = numbered(GROUP_LIST_PAGE).map((number, index) => ({
    id: `priority-${number}`,
    inherited: index > 0,
  }));
  const { getIssue, patchIssue, restore } = stubIssueApi({ ...issue, advances: held });
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(
    prioritiesAnswer([
      {
        description: "",
        id: "priority-last",
        made_at: "2026-11-01T00:00:00Z",
        made_by: { id: "alice", kind: "user" },
        owner: "CORE controller",
        rank: "priority-last",
        state: "live",
        title: "Evals collecting data now",
        work: {
          by_status: {},
          claimed: 0,
          closed_last_7_days: 0,
          newest_event_at: null,
          open_asks: 0,
        },
      },
    ])
  );
  const { unmount } = renderDetails();

  try {
    const row = await drawnRow(PROPERTY_LABELS.advances);
    await waitFor(() => expect(rowLinks(row)).toHaveLength(GROUP_LIST_PAGE));
    expect(
      within(row).queryByRole("button", { name: SHOW_MORE }),
      "a list of one page drew Show more"
    ).toBeNull();

    getIssue.mockResolvedValue({
      ...issue,
      advances: [...held, { id: "priority-last", inherited: false }],
    });
    await user.click(
      within(row).getByRole("button", { name: priorityTriggerName("CORE-1", false) })
    );
    await user.click(await screen.findByRole("option", { name: /Evals collecting data now$/u }));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    await waitFor(() =>
      expect(rowLinks(row), "the added priority stands behind Show more").toHaveLength(
        GROUP_LIST_PAGE + 1
      )
    );
    expect(
      within(row).queryByRole("button", { name: SHOW_MORE }),
      "Show more hides what the reader just added"
    ).toBeNull();
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});
