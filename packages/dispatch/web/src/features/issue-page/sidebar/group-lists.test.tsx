import { expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { api } from "../../../api/client";
import type { IssueCollaborators, IssueDetails } from "../../../api/types";
import { COMPONENT_CHIP } from "../../issue/IssueComponentsLine";
import { specArtifact } from "../../margin/margin-fixture";
import { PHONE_VIEWPORT_QUERY } from "../../shell/useDialog";
import { CONTROL_LABELS } from "../page-words";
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
