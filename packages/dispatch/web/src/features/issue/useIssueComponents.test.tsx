import { beforeAll, expect, spyOn, test } from "bun:test";
import type {
  DispatchEvent,
  Issue,
  IssueComponents,
  IssueCoverage,
  IssueDetails,
} from "@legion/contracts";
import type { ArchitectureTree } from "@legion/contracts/dispatch-api-v2";
import { hashKey, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { jump, onFakeClock, settle } from "../../__tests__/fake-clock";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { issueCoverageQuery, issueQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type { IssueStatus } from "../../lib/issue-status";
import { SEND_DEADLINE_MS } from "../../lib/send-deadline";
import { issue } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { useIssueComponents } from "./useIssueComponents";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const status = issue.status as IssueStatus;

const unassignedTree: ArchitectureTree = {
  components: [],
  not_architectural: [],
  retired_links: [],
  sources: [],
  totals: {
    components_without_work: 0,
    issues_done: 0,
    issues_total: 1,
    not_architectural: 0,
    retired_links: 0,
    unassigned: 1,
  },
  unassigned: [{ key: issue.key, status, title: issue.title }],
};

const notArchitectural: IssueComponents = {
  ids: [],
  inherited_from: null,
  mode: "none",
  reason: "Hiring",
  unknown: [],
};

function useShownComponents() {
  const details = useQuery(issueQuery(issue.key));
  const tree = useQuery({
    queryKey: ["architecture", issue.project],
    queryFn: () => api.getArchitecture(issue.project),
  });
  return {
    components: details.data?.components,
    notArchitectural: tree.data?.not_architectural?.map((row) => row.key),
    tree: tree.data,
    write: useIssueComponents(issue),
  };
}

test("a read of the issue or its tree asked while a components save is out waits for its answer, and the page shows what it reads then", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const detailKey = issueQuery(issue.key).queryKey;
  const treeKey = ["architecture", issue.project];
  const asked: string[] = [];
  const stopListening = client.onAttempt((queryHash) => {
    if (queryHash === hashKey(detailKey) || queryHash === hashKey(treeKey)) asked.push(queryHash);
  });
  const issueReads: ReturnType<typeof Promise.withResolvers<IssueDetails>>[] = [];
  const getIssue = spyOn(api, "getIssue").mockImplementation(() => {
    const read = Promise.withResolvers<IssueDetails>();
    issueReads.push(read);
    return read.promise;
  });
  const treeReads: ReturnType<typeof Promise.withResolvers<ArchitectureTree>>[] = [];
  const getArchitecture = spyOn(api, "getArchitecture").mockImplementation(() => {
    const read = Promise.withResolvers<ArchitectureTree>();
    treeReads.push(read);
    return read.promise;
  });
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const hook = renderHook(useShownComponents, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const savedDetails: IssueDetails = {
    ...issue,
    components: notArchitectural,
    updated_at: "2026-09-09T00:01:00Z",
  };
  const savedTree: ArchitectureTree = {
    ...unassignedTree,
    not_architectural: [
      {
        inherited_from: null,
        key: issue.key,
        reason: "Hiring",
        status,
        title: issue.title,
      },
    ],
    totals: { ...unassignedTree.totals, not_architectural: 1, unassigned: 0 },
    unassigned: [],
  };
  try {
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(getArchitecture).toHaveBeenCalledTimes(1));
    await act(async () => {
      issueReads[0]?.resolve(issue);
      treeReads[0]?.resolve(unassignedTree);
    });
    await waitFor(() => expect(hook.result.current.notArchitectural).toEqual([]));
    expect(hook.result.current.components?.mode).toBe("inherit");

    act(() => {
      void hook.result.current.write.submit({ mode: "none", reason: "Hiring" });
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(hook.result.current.components).toEqual(notArchitectural);
    expect(hook.result.current.notArchitectural).toEqual([issue.key]);

    await act(async () => {
      void client.invalidateQueries({ queryKey: detailKey });
      void client.invalidateQueries({ queryKey: treeKey });
    });
    await waitFor(() => expect(asked).toHaveLength(4));
    expect(getIssue).toHaveBeenCalledTimes(1);
    expect(getArchitecture).toHaveBeenCalledTimes(1);
    expect(hook.result.current.components).toEqual(notArchitectural);
    expect(hook.result.current.notArchitectural).toEqual([issue.key]);

    await act(async () => {
      const { artifacts: _a, children: _c, open_asks: _o, ...answer } = savedDetails;
      save.resolve(answer);
    });
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(getArchitecture).toHaveBeenCalledTimes(2));
    getIssue.mockResolvedValue(savedDetails);
    getArchitecture.mockResolvedValue(savedTree);
    await act(async () => {
      issueReads[1]?.resolve(savedDetails);
      treeReads[1]?.resolve(savedTree);
    });
    await waitFor(() => expect(hook.result.current.tree).toEqual(savedTree));
    await waitFor(() => expect(client.isMutating()).toBe(0));
    expect(client.getQueryData<IssueDetails>(detailKey)).toEqual(savedDetails);
    expect(hook.result.current.components).toEqual(notArchitectural);
  } finally {
    hook.unmount();
    stopListening();
    getArchitecture.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  }
});

function issueUpdated(actor: string, changed: readonly string[]): DispatchEvent {
  return {
    actor: { id: actor, kind: "user" },
    created_at: "2026-09-09T00:01:00Z",
    id: 1,
    issue_key: issue.key,
    notify: false,
    payload: { changed, key: issue.key },
    seq: 1,
    type: "issue.updated",
  } as DispatchEvent;
}

function useShownTitle() {
  return { ...useShownComponents(), title: useQuery(issueQuery(issue.key)).data?.title };
}

test("a title somebody else writes while a components save is out shows once the save's own event has come", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const detailKey = issueQuery(issue.key).queryKey;
  const treeKey = ["architecture", issue.project];
  const asked: string[] = [];
  const stopListening = client.onAttempt((queryHash) => {
    if (queryHash === hashKey(detailKey) || queryHash === hashKey(treeKey)) asked.push(queryHash);
  });
  const issueAnswers: ((details: IssueDetails) => void)[] = [];
  const getIssue = spyOn(api, "getIssue").mockImplementation(() => {
    const read = Promise.withResolvers<IssueDetails>();
    issueAnswers.push(read.resolve);
    return read.promise;
  });
  const treeAnswers: ((tree: ArchitectureTree) => void)[] = [];
  const getArchitecture = spyOn(api, "getArchitecture").mockImplementation(() => {
    const read = Promise.withResolvers<ArchitectureTree>();
    treeAnswers.push(read.resolve);
    return read.promise;
  });
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const hook = renderHook(useShownTitle, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const title = "Review the spec and the plan";
  const savedDetails: IssueDetails = {
    ...issue,
    components: notArchitectural,
    title,
    updated_at: "2026-09-09T00:01:00Z",
  };
  const savedTree: ArchitectureTree = {
    ...unassignedTree,
    not_architectural: [{ inherited_from: null, key: issue.key, reason: "Hiring", status, title }],
    totals: { ...unassignedTree.totals, not_architectural: 1, unassigned: 0 },
    unassigned: [],
  };
  try {
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(getArchitecture).toHaveBeenCalledTimes(1));
    await act(async () => {
      issueAnswers[0]?.(issue);
      treeAnswers[0]?.(unassignedTree);
    });
    await waitFor(() => expect(hook.result.current.notArchitectural).toEqual([]));

    act(() => {
      void hook.result.current.write.submit({ mode: "none", reason: "Hiring" });
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(hook.result.current.components).toEqual(notArchitectural);
    expect(hook.result.current.notArchitectural).toEqual([issue.key]);

    await act(async () => {
      hearLiveEvent(client, issueUpdated("bob", ["title"]), "alice");
      void client.invalidateQueries({ queryKey: detailKey });
      void client.invalidateQueries({ queryKey: treeKey });
    });
    await waitFor(() => expect(asked).toHaveLength(4));
    expect(getIssue).toHaveBeenCalledTimes(1);
    expect(getArchitecture).toHaveBeenCalledTimes(1);
    expect(hook.result.current.title).toBe(issue.title);

    await act(async () => {
      hearLiveEvent(client, issueUpdated("alice", ["components"]), "alice");
      void client.invalidateQueries({ queryKey: detailKey });
      void client.invalidateQueries({ queryKey: treeKey });
    });
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(getArchitecture).toHaveBeenCalledTimes(2));
    getIssue.mockResolvedValue(savedDetails);
    getArchitecture.mockResolvedValue(savedTree);
    await act(async () => {
      issueAnswers[1]?.(savedDetails);
      treeAnswers[1]?.(savedTree);
    });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(hook.result.current.title).toBe(title);
    expect(hook.result.current.components).toEqual(notArchitectural);
    expect(hook.result.current.tree).toEqual(savedTree);
    expect(client.isMutating()).toBe(1);

    await act(async () => {
      const { artifacts: _a, children: _c, open_asks: _o, ...answer } = savedDetails;
      save.resolve(answer);
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
  } finally {
    hook.unmount();
    stopListening();
    getArchitecture.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  }
});

interface SavedAs {
  readonly answer: Issue;
  readonly details: IssueDetails;
  readonly tree: ArchitectureTree;
}

function savedAs(reason: string): SavedAs {
  const details: IssueDetails = {
    ...issue,
    components: { ...notArchitectural, reason },
    updated_at: "2026-09-09T00:01:00Z",
  };
  const { artifacts: _a, children: _c, open_asks: _o, ...answer } = details;
  return {
    answer,
    details,
    tree: {
      ...unassignedTree,
      not_architectural: [
        { inherited_from: null, key: issue.key, reason, status, title: issue.title },
      ],
      totals: { ...unassignedTree.totals, not_architectural: 1, unassigned: 0 },
      unassigned: [],
    },
  };
}

async function twoSavesOut(beforeSecond?: () => Promise<void>) {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const detailKey = issueQuery(issue.key).queryKey;
  const treeKey = ["architecture", issue.project];
  const asked: string[] = [];
  const stopListening = client.onAttempt((queryHash) => {
    if (queryHash === hashKey(detailKey) || queryHash === hashKey(treeKey)) asked.push(queryHash);
  });
  const issueAnswers: ((details: IssueDetails) => void)[] = [];
  const getIssue = spyOn(api, "getIssue").mockImplementation(() => {
    const read = Promise.withResolvers<IssueDetails>();
    issueAnswers.push(read.resolve);
    return read.promise;
  });
  const treeAnswers: ((tree: ArchitectureTree) => void)[] = [];
  const getArchitecture = spyOn(api, "getArchitecture").mockImplementation(() => {
    const read = Promise.withResolvers<ArchitectureTree>();
    treeAnswers.push(read.resolve);
    return read.promise;
  });
  const saveAnswers: ((answer: Issue) => void)[] = [];
  const patchIssue = answerIssuePatches().mockImplementation(() => {
    const save = Promise.withResolvers<Issue>();
    saveAnswers.push(save.resolve);
    return save.promise;
  });
  const hook = renderHook(useShownComponents, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const stop = () => {
    hook.unmount();
    stopListening();
    getArchitecture.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  };
  try {
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(getArchitecture).toHaveBeenCalledTimes(1));
    await act(async () => {
      issueAnswers[0]?.(issue);
      treeAnswers[0]?.(unassignedTree);
    });
    await waitFor(() => expect(hook.result.current.notArchitectural).toEqual([]));

    act(() => {
      void hook.result.current.write.submit({ mode: "none", reason: "Hiring" });
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await beforeSecond?.();
    act(() => {
      void hook.result.current.write.submit({ mode: "none", reason: "Hiring, for now" });
    });
    await waitFor(() => expect(hook.result.current.components?.reason).toBe("Hiring, for now"));
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } catch (error) {
    stop();
    throw error;
  }
  return {
    asked,
    client,
    getArchitecture,
    getIssue,
    hook,
    issueAnswers,
    patchIssue,
    readAgain: () => {
      void client.invalidateQueries({ queryKey: detailKey });
      void client.invalidateQueries({ queryKey: treeKey });
    },
    saveAnswers,
    stop,
    treeAnswers,
  };
}

test("one components event ends the hold of the first of two saves out, and a read of the issue or its tree waits for the second's", async () => {
  const saves = await twoSavesOut();
  const later = savedAs("Hiring, for now");
  try {
    await act(async () => {
      hearLiveEvent(saves.client, issueUpdated("alice", ["components"]), "alice");
      saves.readAgain();
      await settle();
    });
    await waitFor(() => expect(saves.asked).toHaveLength(4));
    expect(saves.getIssue).toHaveBeenCalledTimes(1);
    expect(saves.getArchitecture).toHaveBeenCalledTimes(1);
    expect(saves.hook.result.current.components?.reason).toBe("Hiring, for now");

    await act(async () => {
      saves.saveAnswers[0]?.(savedAs("Hiring").answer);
      await settle();
    });
    await waitFor(() => expect(saves.patchIssue).toHaveBeenCalledTimes(2));
    expect(saves.getIssue).toHaveBeenCalledTimes(1);
    expect(saves.getArchitecture).toHaveBeenCalledTimes(1);

    await act(async () => {
      hearLiveEvent(saves.client, issueUpdated("alice", ["components"]), "alice");
    });
    await waitFor(() => expect(saves.getIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(saves.getArchitecture).toHaveBeenCalledTimes(2));
    saves.getIssue.mockResolvedValue(later.details);
    saves.getArchitecture.mockResolvedValue(later.tree);
    await act(async () => {
      saves.issueAnswers[1]?.(later.details);
      saves.treeAnswers[1]?.(later.tree);
      saves.saveAnswers[1]?.(later.answer);
    });
    await waitFor(() => expect(saves.client.isMutating()).toBe(0));
    await waitFor(() => expect(saves.client.isFetching()).toBe(0));
    expect(saves.hook.result.current.components).toEqual(later.details.components);
    expect(saves.hook.result.current.tree).toEqual(later.tree);
  } finally {
    saves.stop();
  }
});

async function answerFirstThenEvents(beforeSecond?: () => Promise<void>): Promise<void> {
  const saves = await twoSavesOut(beforeSecond);
  const later = savedAs("Hiring, for now");
  try {
    await act(async () => {
      saves.saveAnswers[0]?.(savedAs("Hiring").answer);
      await settle();
    });
    await waitFor(() => expect(saves.patchIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(saves.asked).toHaveLength(4));
    expect(saves.getIssue).toHaveBeenCalledTimes(1);
    expect(saves.getArchitecture).toHaveBeenCalledTimes(1);

    await act(async () => {
      hearLiveEvent(saves.client, issueUpdated("alice", ["components"]), "alice");
      await settle();
    });
    expect(saves.getIssue).toHaveBeenCalledTimes(1);
    expect(saves.getArchitecture).toHaveBeenCalledTimes(1);
    expect(saves.hook.result.current.components?.reason).toBe("Hiring, for now");

    await act(async () => {
      hearLiveEvent(saves.client, issueUpdated("alice", ["components"]), "alice");
    });
    await waitFor(() => expect(saves.getIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(saves.getArchitecture).toHaveBeenCalledTimes(2));
    saves.getIssue.mockResolvedValue(later.details);
    saves.getArchitecture.mockResolvedValue(later.tree);
    await act(async () => {
      saves.issueAnswers[1]?.(later.details);
      saves.treeAnswers[1]?.(later.tree);
      saves.saveAnswers[1]?.(later.answer);
    });
    await waitFor(() => expect(saves.client.isMutating()).toBe(0));
    await waitFor(() => expect(saves.client.isFetching()).toBe(0));
    expect(saves.hook.result.current.components).toEqual(later.details.components);
    expect(saves.hook.result.current.tree).toEqual(later.tree);
  } finally {
    saves.stop();
  }
}

test("a components save's event that comes after its answer leaves the hold of the save pressed after it", async () => {
  await answerFirstThenEvents();
});

test("a components save past its deadline takes its own event after its answer, and leaves the hold of the save pressed after it", async () => {
  await onFakeClock(() => answerFirstThenEvents(() => jump(SEND_DEADLINE_MS)));
});

function coverage(gaps: string[]): IssueCoverage {
  return {
    gaps,
    has_plan: true,
    issue: issue.key,
    requirements: [],
    spec_artifact_id: "artifact-1",
  };
}

function useShownCoverage() {
  return { ...useShownComponents(), coverage: useQuery(issueCoverageQuery(issue.key)).data };
}

test("a read of the issue's coverage asked while a components save is out goes at once", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const coverageKey = issueCoverageQuery(issue.key).queryKey;
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(unassignedTree);
  const coverageAnswers: ((read: IssueCoverage) => void)[] = [];
  const getIssueCoverage = spyOn(api, "getIssueCoverage").mockImplementation(() => {
    const read = Promise.withResolvers<IssueCoverage>();
    coverageAnswers.push(read.resolve);
    return read.promise;
  });
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const hook = renderHook(useShownCoverage, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  try {
    await waitFor(() => expect(getIssueCoverage).toHaveBeenCalledTimes(1));
    await act(async () => {
      coverageAnswers[0]?.(coverage(["R1"]));
    });
    await waitFor(() => expect(hook.result.current.coverage).toEqual(coverage(["R1"])));
    await waitFor(() => expect(hook.result.current.notArchitectural).toEqual([]));

    act(() => {
      void hook.result.current.write.submit({ mode: "none", reason: "Hiring" });
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(hook.result.current.notArchitectural).toEqual([issue.key]);

    await act(async () => {
      void client.invalidateQueries({ exact: true, queryKey: coverageKey });
    });
    await waitFor(() => expect(getIssueCoverage).toHaveBeenCalledTimes(2));
    await act(async () => {
      coverageAnswers[1]?.(coverage(["R1", "R2"]));
    });
    await waitFor(() => expect(hook.result.current.coverage).toEqual(coverage(["R1", "R2"])));
    expect(client.isMutating()).toBe(1);

    getIssueCoverage.mockResolvedValue(coverage(["R1", "R2"]));
    await act(async () => {
      const { artifacts: _a, children: _c, open_asks: _o, ...answer } = issue;
      save.resolve({ ...answer, components: notArchitectural });
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
  } finally {
    hook.unmount();
    getIssueCoverage.mockRestore();
    getArchitecture.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  }
});

test("a read of the issue's coverage already out at a components press is not cancelled, and its answer shows", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const coverageKey = issueCoverageQuery(issue.key).queryKey;
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(unassignedTree);
  const coverageAnswers: ((read: IssueCoverage) => void)[] = [];
  const getIssueCoverage = spyOn(api, "getIssueCoverage").mockImplementation(() => {
    const read = Promise.withResolvers<IssueCoverage>();
    coverageAnswers.push(read.resolve);
    return read.promise;
  });
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const hook = renderHook(useShownCoverage, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  try {
    await waitFor(() => expect(getIssueCoverage).toHaveBeenCalledTimes(1));
    await act(async () => {
      coverageAnswers[0]?.(coverage(["R1"]));
    });
    await waitFor(() => expect(hook.result.current.coverage).toEqual(coverage(["R1"])));
    await waitFor(() => expect(hook.result.current.notArchitectural).toEqual([]));

    await act(async () => {
      void client.invalidateQueries({ exact: true, queryKey: coverageKey });
    });
    await waitFor(() => expect(getIssueCoverage).toHaveBeenCalledTimes(2));

    act(() => {
      void hook.result.current.write.submit({ mode: "none", reason: "Hiring" });
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(hook.result.current.notArchitectural).toEqual([issue.key]);
    expect(client.getQueryState(coverageKey)?.fetchStatus).toBe("fetching");

    await act(async () => {
      coverageAnswers[1]?.(coverage(["R1", "R2"]));
    });
    await waitFor(() => expect(hook.result.current.coverage).toEqual(coverage(["R1", "R2"])));
    expect(getIssueCoverage).toHaveBeenCalledTimes(2);
    expect(client.isMutating()).toBe(1);

    getIssueCoverage.mockResolvedValue(coverage(["R1", "R2"]));
    await act(async () => {
      const { artifacts: _a, children: _c, open_asks: _o, ...answer } = issue;
      save.resolve({ ...answer, components: notArchitectural });
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
  } finally {
    hook.unmount();
    getIssueCoverage.mockRestore();
    getArchitecture.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  }
});

function useWholeIssueComponents() {
  const details = useQuery(issueQuery(issue.key, true));
  return { components: details.data?.components, write: useIssueComponents(issue) };
}

test("a page that reads the whole issue shows a components press before its save answers", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery(issue.key, true).queryKey, issue);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(unassignedTree);
  const hook = renderHook(useWholeIssueComponents, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  try {
    await waitFor(() => expect(hook.result.current.components?.mode).toBe("inherit"));
    act(() => {
      void hook.result.current.write.submit({ mode: "none", reason: "Hiring" });
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(hook.result.current.components).toEqual(notArchitectural));

    await act(async () => {
      const { artifacts: _a, children: _c, open_asks: _o, ...answer } = issue;
      save.resolve({ ...answer, components: notArchitectural });
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
  } finally {
    hook.unmount();
    getArchitecture.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  }
});
