import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { ArchitectureSource, DisplayTree, IssueComponents } from "@legion/contracts";
import type { ArchitectureTree } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { countEngineParses, displayTree } from "../../__tests__/display-trees";
import { realClock } from "../../__tests__/fake-clock";
import { expectWords } from "../../__tests__/held-press";
import { expectSaidUnderClosedDetails, InDetails, pressDetails } from "../../__tests__/in-details";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import {
  ADD_SOURCE,
  ADD_SOURCE_PATH,
  IssueComponentsLine,
  NO_SOURCE,
  SOURCES_LOADING,
} from "./IssueComponentsLine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const tree: ArchitectureTree = {
  components: [
    {
      dependencies: [],
      depends_on: [],
      done: 0,
      external: false,
      id: "dispatch-server",
      issues: [],
      own_done: 0,
      own_total: 0,
      parent: null,
      paths: [],
      prose: "",
      source: "legion/legion",
      title: "Dispatch server",
      total: 0,
    },
    {
      dependencies: [],
      depends_on: [],
      done: 0,
      external: true,
      id: "github",
      issues: [],
      own_done: 0,
      own_total: 0,
      parent: null,
      paths: [],
      prose: "",
      source: "legion/legion",
      title: "GitHub",
      total: 0,
    },
    {
      dependencies: [],
      depends_on: [],
      done: 0,
      external: false,
      id: "infra-cluster",
      issues: [],
      own_done: 0,
      own_total: 0,
      parent: null,
      paths: [],
      prose: "",
      source: "acme/infra",
      title: "Cluster",
      total: 0,
    },
  ],
  not_architectural: [],
  retired_links: [],
  sources: [
    {
      branch: "main",
      last_commit: "abc",
      last_error: null,
      last_sync_at: "2026-09-17T00:00:00Z",
      repo: "legion/legion",
    },
    {
      branch: "main",
      last_commit: "def",
      last_error: null,
      last_sync_at: "2026-09-17T00:00:00Z",
      repo: "acme/infra",
    },
  ],
  totals: {
    components_without_work: 1,
    issues_done: 0,
    issues_total: 0,
    not_architectural: 0,
    retired_links: 0,
    unassigned: 0,
  },
  unassigned: [],
};

const source: ArchitectureSource = {
  branch: "main",
  components: 2,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: "3be61df5be90",
  last_error: null,
  last_sync_at: "2026-09-17T00:00:00Z",
  project: "CORE",
  repo: "legion/legion",
};

function renderLine(
  components: IssueComponents,
  architecture: ArchitectureTree | undefined,
  reasonTree?: DisplayTree,
  around: (line: ReactNode) => ReactNode = (line) => line
) {
  const listProjectArchitectureSources = spyOn(api, "listProjectArchitectureSources");
  const getArchitecture = spyOn(api, "getArchitecture");
  if (architecture === undefined) {
    listProjectArchitectureSources.mockResolvedValue([]);
    getArchitecture.mockRejectedValue(new ApiError(404, { code: "SOURCE_NOT_FOUND" }));
  } else {
    listProjectArchitectureSources.mockResolvedValue([
      source,
      { ...source, components: 1, repo: "acme/infra" },
    ]);
    getArchitecture.mockResolvedValue(architecture);
  }
  const patchIssue = answerIssuePatches();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        {around(
          <IssueComponentsLine
            issue={{
              components,
              key: "CORE-7",
              project: "CORE",
              status: "todo",
              title: "Ship",
              ...(reasonTree === undefined ? {} : { components_reason_tree: reasonTree }),
            }}
          />
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    ...view,
    getArchitecture,
    listProjectArchitectureSources,
    patchIssue,
    q: within(view.container),
    queryClient,
    unmountAll: () => {
      view.unmount();
      getArchitecture.mockRestore();
      listProjectArchitectureSources.mockRestore();
      patchIssue.mockRestore();
    },
  };
}

test("IssueComponentsLine reads Not attached, and without an architecture source says why it is read-only and links to Settings", async () => {
  const view = renderLine(
    { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    undefined
  );
  try {
    await waitFor(() => expect(view.listProjectArchitectureSources).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(view.q.getByTestId("issue-components").textContent).toBe(
        `Not attached${NO_SOURCE} ${ADD_SOURCE}`
      )
    );
    expect(view.q.getByRole("link", { name: ADD_SOURCE })).toHaveAttribute("href", ADD_SOURCE_PATH);
    expect(
      view.q.queryByRole("button", { name: "Edit components of CORE-7" })
    ).not.toBeInTheDocument();
    expect(view.getArchitecture).not.toHaveBeenCalled();
  } finally {
    view.unmountAll();
  }
});

function renderOverSources(read: () => Promise<ArchitectureSource[]>) {
  const listProjectArchitectureSources = spyOn(api, "listProjectArchitectureSources");
  listProjectArchitectureSources.mockImplementationOnce(read);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <IssueComponentsLine
          issue={{
            components: {
              mode: "inherit",
              ids: [],
              unknown: [],
              reason: null,
              inherited_from: null,
            },
            key: "CORE-7",
            project: "CORE",
            status: "todo",
            title: "Ship",
          }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    listProjectArchitectureSources,
    q: within(view.container),
    unmountAll: () => {
      view.unmount();
      listProjectArchitectureSources.mockRestore();
    },
  };
}

test("while the sources read is out the line says it is loading and offers no control", async () => {
  const answer = Promise.withResolvers<ArchitectureSource[]>();
  const view = renderOverSources(() => answer.promise);
  try {
    expect(view.q.getByRole("status")).toHaveTextContent(SOURCES_LOADING);
    expect(view.q.queryByRole("button")).not.toBeInTheDocument();
    answer.resolve([source]);
    expect(await view.q.findByRole("button", { name: "Edit components of CORE-7" })).toBeDefined();
    expect(view.q.queryByText(SOURCES_LOADING)).not.toBeInTheDocument();
  } finally {
    view.unmountAll();
  }
});

test("a failed source read says Components unavailable with Retry, and a retried answer offers the picker", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<ArchitectureSource[]>();
  const view = renderOverSources(() => answer.promise);
  const { q } = view;
  try {
    answer.reject(
      new NetworkError("/api/v1/projects/CORE/architecture-sources", new Error("offline"))
    );
    expect(await q.findByText(/Components unavailable/)).toBeDefined();
    expect(q.queryByRole("button", { name: "Edit components of CORE-7" })).not.toBeInTheDocument();

    view.listProjectArchitectureSources.mockResolvedValue([source]);
    await user.click(q.getByRole("button", { name: "Retry" }));
    expect(await q.findByRole("button", { name: "Edit components of CORE-7" })).toBeDefined();
    expect(q.queryByText(/Components unavailable/)).not.toBeInTheDocument();
  } finally {
    view.unmountAll();
  }
});

test("IssueComponentsLine lists an explicit set as chips, marks retired ids, and links the ancestor it came from", () => {
  const view = renderLine(
    {
      mode: "explicit",
      ids: ["dispatch-server", "web"],
      unknown: ["legacy-ui"],
      reason: null,
      inherited_from: "CORE-1",
    },
    undefined
  );
  try {
    view.q.getByText("dispatch-server");
    view.q.getByText("web");
    const retired = view.q.getByText("retired: legacy-ui");
    expect(retired).toHaveAttribute(
      "title",
      "legacy-ui is no longer in the project's architecture model"
    );
    const ancestor = view.q.getByRole("link", { name: "CORE-1" }) as HTMLAnchorElement;
    expect(ancestor).toHaveAttribute("href", "/issues/CORE-1");
    expect(view.q.getByTestId("issue-components")).toHaveTextContent("inherited from CORE-1");
  } finally {
    view.unmountAll();
  }
});

test("IssueComponentsLine shows a none attachment with its reason, drawn as the markdown it is", async () => {
  const view = renderLine(
    { mode: "none", ids: [], unknown: [], reason: "hiring, **not** code", inherited_from: null },
    undefined
  );
  try {
    await waitFor(() =>
      expect(view.q.getByTestId("issue-components").textContent).toBe(
        `None — hiring, not code${NO_SOURCE} ${ADD_SOURCE}`
      )
    );
    expect(within(view.q.getByTestId("issue-components")).getByText("not").tagName).toBe("STRONG");
    expect(view.q.getAllByRole("link").map((link) => link.textContent)).toEqual([ADD_SOURCE]);
  } finally {
    view.unmountAll();
  }
});

test("IssueComponentsLine draws a none attachment's reason from the tree the issue read sends", async () => {
  const reasonTree = displayTree("hiring, **not** code, for now");
  const parses = countEngineParses();
  try {
    const view = renderLine(
      { mode: "none", ids: [], unknown: [], reason: "hiring, **not** code", inherited_from: null },
      undefined,
      reasonTree
    );
    try {
      await waitFor(() =>
        expect(view.q.getByTestId("issue-components").textContent).toBe(
          `None — hiring, not code, for now${NO_SOURCE} ${ADD_SOURCE}`
        )
      );
      expect(within(view.q.getByTestId("issue-components")).getByText("not").tagName).toBe(
        "STRONG"
      );
      expect(parses.count()).toBe(0);
    } finally {
      view.unmountAll();
    }
  } finally {
    parses.restore();
  }
});

test("with architecture sources the line offers the picker with every source's components, fetching the tree only once it opens, and PATCHes an explicit set, saying so until the answer", async () => {
  const user = userEvent.setup();
  const view = renderLine(
    { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    tree
  );
  try {
    const saved = Promise.withResolvers<never>();
    view.patchIssue.mockReturnValue(saved.promise);
    const trigger = await view.q.findByRole("button", { name: "Edit components of CORE-7" });
    expect(trigger.textContent).toBe("Set components");
    expect(view.getArchitecture).not.toHaveBeenCalled();
    await user.click(trigger);
    await waitFor(() => expect(view.getArchitecture).toHaveBeenCalledTimes(1));
    const option = await screen.findByRole("option", { name: "dispatch-server · Dispatch server" });
    const listbox = screen.getByRole("listbox", { name: "Components options" });
    expect(
      within(listbox)
        .getAllByRole("option")
        .map((row) => row.textContent)
    ).toEqual(["dispatch-server · Dispatch server", "infra-cluster · Cluster"]);
    await user.click(option);
    await user.click(screen.getByRole("option", { name: "infra-cluster · Cluster" }));
    screen.getByRole("combobox", { name: "Search components" }).focus();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
    expect(view.patchIssue).toHaveBeenCalledWith(
      "CORE-7",
      {
        components: { ids: ["dispatch-server", "infra-cluster"], mode: "explicit" },
      },
      keyedAttempt
    );
    expectWords(trigger, { name: "Saving components of CORE-7", words: "Saving…" });
    await act(async () => saved.resolve({} as never));
    await waitFor(() =>
      expectWords(trigger, { name: "Edit components of CORE-7", words: "Set components" })
    );
  } finally {
    view.unmountAll();
  }
});

test("an explicit set naming components of two sources shows each as a bare id chip", async () => {
  const view = renderLine(
    {
      mode: "explicit",
      ids: ["dispatch-server", "infra-cluster"],
      unknown: [],
      reason: null,
      inherited_from: null,
    },
    tree
  );
  try {
    await waitFor(() =>
      expect(view.q.getByTestId("issue-components").textContent).toBe(
        "dispatch-serverinfra-cluster+"
      )
    );
  } finally {
    view.unmountAll();
  }
});

test.each(lateEndings)(
  "components %s say they may have been saved, not a message's words",
  async (_ending, { end, stopped }) => {
    const view = renderLine(
      { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
      tree,
      undefined,
      (line) => <InDetails label="Components">{line}</InDetails>
    );
    try {
      view.patchIssue.mockRejectedValue(
        new NetworkError("/api/v1/issues/CORE-7", new TypeError("Failed to fetch"))
      );
      act(() => {
        view.queryClient.setQueryData(["whoami"], {
          event_head: "0",
          kind: "user",
          login: "alice",
        });
      });
      pressDetails(true);
      await userEvent
        .setup()
        .click(await view.q.findByRole("button", { name: "Edit components of CORE-7" }));
      const option = await screen.findByRole("option", {
        name: "dispatch-server · Dispatch server",
      });
      jest.useFakeTimers();
      const user = userOnFakeClock();
      await user.click(option);
      screen.getByRole("combobox", { name: "Search components" }).focus();
      await user.keyboard("{Escape}");
      await end(view.queryClient, view.patchIssue);
      const words = stoppedWriteNote("the components of CORE-7", "saved", {
        anew: "They are read again from Dispatch, and saving them again sends a new write.",
        stopped,
      });
      expect(view.q.getByRole("alert").textContent).toBe(words);
      expectSaidUnderClosedDetails("Components", words, stopped);
    } finally {
      realClock();
      view.unmountAll();
      view.queryClient.clear();
    }
  }
);
