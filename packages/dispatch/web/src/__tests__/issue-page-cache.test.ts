import { describe, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../api/client";
import { unknownEventTargets } from "../api/event-refresh";
import { landIssueWrite, mergeIssue } from "../api/issue-cache";
import { liveSocketFor } from "../api/live-socket";
import { issuePageQuery, issueQuery } from "../api/queries";
import { DispatchQueryClient } from "../api/query-client";
import { refreshQueries } from "../api/query-refresh";
import type { ArchitectureTree, Artifact, DispatchEvent, IssueDetails } from "../api/types";
import { AuthGate } from "../app";
import { ThreadBody } from "../features/inbox/ThreadBody";
import { answeredLooks, cachedLook, cacheOf, shownOn } from "../features/issue/issue-field-looks";
import { IssuePageReadContext, useIssueRead } from "../features/issue/issue-page-read";
import { useIssueComponents } from "../features/issue/useIssueComponents";
import { comment, issue as fixture, specArtifact } from "../features/margin/margin-fixture";
import { useRecordRecents } from "../features/search/recents";
import { replyRow } from "../features/threads/replies-fixture";
import { answerIssuePageReads } from "./issue-page-reads";
import { installFakeLiveSockets } from "./live-socket-harness";
import { answerRequests } from "./network";
import { answerIssuePatches } from "./send-answers";
import "../features/dashboard/DashboardTab";
import "../features/issue/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";

describe("issue read forms and cache writes", () => {
  test("page readers and recents use the page's form while unrelated readers use the shared entry", async () => {
    const calls: { key: string; form: string | undefined }[] = [];
    const getIssue = spyOn(api, "getIssue").mockImplementation(async (key, options) => {
      calls.push({ form: options?.referenced_by_count, key });
      return {
        ...fixture,
        key,
        referenced_by_count:
          options?.referenced_by_count === "stored"
            ? 33
            : options?.referenced_by_count === "stored_or_live"
              ? 22
              : 11,
      };
    });

    try {
      const todayClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const todayHook = renderHook(
        () => ({
          other: useIssueRead("CORE-9"),
          own: useIssueRead("CORE-1"),
        }),
        {
          wrapper: ({ children }: { children: ReactNode }) =>
            createElement(
              QueryClientProvider,
              { client: todayClient },
              createElement(
                IssuePageReadContext.Provider,
                { value: { form: "stored_or_live", key: "CORE-1" } },
                children
              )
            ),
        }
      );
      await waitFor(() => {
        expect(todayHook.result.current.own.data?.referenced_by_count).toBe(22);
        expect(todayHook.result.current.other.data?.referenced_by_count).toBe(11);
      });
      expect(
        todayClient.getQueryData<IssueDetails>(["issue", "CORE-1", "page", "stored_or_live"])
          ?.referenced_by_count
      ).toBe(22);
      expect(todayClient.getQueryData(["issue", "CORE-1"])).toBeUndefined();
      expect(todayClient.getQueryData<IssueDetails>(["issue", "CORE-9"])?.referenced_by_count).toBe(
        11
      );
      todayHook.unmount();

      const newClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const newHook = renderHook(
        () => ({
          other: useIssueRead("CORE-9"),
          own: useIssueRead("CORE-1"),
        }),
        {
          wrapper: ({ children }: { children: ReactNode }) =>
            createElement(
              QueryClientProvider,
              { client: newClient },
              createElement(
                IssuePageReadContext.Provider,
                { value: { form: "stored", key: "CORE-1" } },
                children
              )
            ),
        }
      );
      await waitFor(() => {
        expect(newHook.result.current.own.data?.referenced_by_count).toBe(33);
        expect(newHook.result.current.other.data?.referenced_by_count).toBe(11);
      });
      expect(
        newClient.getQueryData<IssueDetails>(["issue", "CORE-1", "page", "stored"])
          ?.referenced_by_count
      ).toBe(33);
      expect(newClient.getQueryData(["issue", "CORE-1"])).toBeUndefined();
      expect(newClient.getQueryData<IssueDetails>(["issue", "CORE-9"])?.referenced_by_count).toBe(
        11
      );
      newHook.unmount();

      const outsideClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const outsideHook = renderHook(() => useIssueRead("CORE-1"), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(QueryClientProvider, { client: outsideClient }, children),
      });
      await waitFor(() => expect(outsideHook.result.current.data?.referenced_by_count).toBe(11));
      expect(
        outsideClient.getQueryData<IssueDetails>(["issue", "CORE-1"])?.referenced_by_count
      ).toBe(11);
      expect(outsideClient.getQueryData(["issue", "CORE-1", "page", "stored"])).toBeUndefined();
      expect(
        outsideClient.getQueryData(["issue", "CORE-1", "page", "stored_or_live"])
      ).toBeUndefined();
      outsideHook.unmount();

      const recentsTodayClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      recentsTodayClient.setQueryData(["whoami"], {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      const recentsToday = renderHook(() => useRecordRecents(), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(
            MemoryRouter,
            { initialEntries: ["/issues/CORE-1"] },
            createElement(QueryClientProvider, { client: recentsTodayClient }, children)
          ),
      });
      await waitFor(() =>
        expect(
          recentsTodayClient.getQueryData<IssueDetails>([
            "issue",
            "CORE-1",
            "page",
            "stored_or_live",
          ])?.referenced_by_count
        ).toBe(22)
      );
      expect(recentsTodayClient.getQueryData(["issue", "CORE-1"])).toBeUndefined();
      recentsToday.unmount();

      const recentsNewClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      recentsNewClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
      const recentsNew = renderHook(() => useRecordRecents(), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(
            MemoryRouter,
            { initialEntries: ["/issues/CORE-1?issue_page=new"] },
            createElement(QueryClientProvider, { client: recentsNewClient }, children)
          ),
      });
      await waitFor(() =>
        expect(
          recentsNewClient.getQueryData<IssueDetails>(["issue", "CORE-1", "page", "stored"])
            ?.referenced_by_count
        ).toBe(33)
      );
      expect(recentsNewClient.getQueryData(["issue", "CORE-1"])).toBeUndefined();
      recentsNew.unmount();

      const callsBeforeOther = calls.length;
      const recentsOtherClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      recentsOtherClient.setQueryData(["whoami"], {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      const recentsOther = renderHook(() => useRecordRecents(), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(
            MemoryRouter,
            { initialEntries: ["/"] },
            createElement(QueryClientProvider, { client: recentsOtherClient }, children)
          ),
      });
      expect(calls.length).toBe(callsBeforeOther);
      recentsOther.unmount();
    } finally {
      getIssue.mockRestore();
    }
  });

  function seedThreeEntries(client: QueryClient, patch: Partial<IssueDetails> = {}): void {
    client.setQueryData<IssueDetails>(["issue", fixture.key], {
      ...fixture,
      ...patch,
      referenced_by_count: 11,
    });
    client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"], {
      ...fixture,
      ...patch,
      referenced_by_count: null,
    });
    client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"], {
      ...fixture,
      ...patch,
      referenced_by_count: 22,
    });
  }

  test("mergeIssue reaches shared and both page entries and keeps each entry's own referenced_by_count", () => {
    const client = new QueryClient();
    seedThreeEntries(client, { title: "Before" });

    mergeIssue(client, { ...fixture, title: "After" });

    expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.title).toBe("After");
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.referenced_by_count).toBe(11);
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])?.title).toBe(
      "After"
    );
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])
        ?.referenced_by_count
    ).toBeNull();
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])?.title
    ).toBe("After");
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
        ?.referenced_by_count
    ).toBe(22);
  });

  test("landIssueWrite merges across shared and both page entries keeping each count, and invalidates all three when answer is null", () => {
    const client = new QueryClient();
    seedThreeEntries(client, { title: "Before" });

    landIssueWrite(client, fixture.key, { ...fixture, title: "Landed" });
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.title).toBe("Landed");
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.referenced_by_count).toBe(11);
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])?.title).toBe(
      "Landed"
    );
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])
        ?.referenced_by_count
    ).toBeNull();
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])?.title
    ).toBe("Landed");
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
        ?.referenced_by_count
    ).toBe(22);

    landIssueWrite(client, fixture.key, null);
    expect(client.getQueryState(["issue", fixture.key])?.isInvalidated).toBe(true);
    expect(client.getQueryState(["issue", fixture.key, "page", "stored"])?.isInvalidated).toBe(
      true
    );
    expect(
      client.getQueryState(["issue", fixture.key, "page", "stored_or_live"])?.isInvalidated
    ).toBe(true);
  });

  test("useIssueComponents optimistic write and rollback reach shared and both page entries and keep each count", async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    seedThreeEntries(client);
    const tree: ArchitectureTree = {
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
      unassigned: [{ key: fixture.key, status: fixture.status, title: fixture.title }],
    };
    client.setQueryData(["architecture", fixture.project], tree);

    const save = Promise.withResolvers<never>();
    const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);

    const hook = renderHook(
      () =>
        useIssueComponents({
          key: fixture.key,
          project: fixture.project,
          status: fixture.status,
          title: fixture.title,
        }),
      {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(QueryClientProvider, { client }, children),
      }
    );

    try {
      let resultPromise: Promise<boolean> | undefined;
      await act(async () => {
        resultPromise = hook.result.current.submit({ mode: "none", reason: "Not arch" });
      });

      await waitFor(() => {
        expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.components?.mode).toBe(
          "none"
        );
        expect(
          client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])?.components
            ?.mode
        ).toBe("none");
        expect(
          client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
            ?.components?.mode
        ).toBe("none");
      });
      expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.referenced_by_count).toBe(
        11
      );
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])
          ?.referenced_by_count
      ).toBeNull();
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
          ?.referenced_by_count
      ).toBe(22);

      client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"], (current) =>
        current === undefined ? undefined : { ...current, referenced_by_count: 33 }
      );

      await act(async () => {
        save.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "Issue is closed" }));
        await resultPromise;
      });

      expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.components).toEqual(
        fixture.components
      );
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])?.components
      ).toEqual(fixture.components);
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
          ?.components
      ).toEqual(fixture.components);
      expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.referenced_by_count).toBe(
        11
      );
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])
          ?.referenced_by_count
      ).toBe(33);
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
          ?.referenced_by_count
      ).toBe(22);
    } finally {
      hook.unmount();
      patchIssue.mockRestore();
    }
  });

  test("issue-field-looks (cacheOf, cachedLook, shownOn, answeredLooks) handles shared and both page entries and keeps each count", () => {
    expect(cacheOf(["issue", "CORE-1"])).toBe("detail");
    expect(cacheOf(["issue", "CORE-1", "page", "stored"])).toBe("detail");
    expect(cacheOf(["issue", "CORE-1", "page", "stored_or_live"])).toBe("detail");
    expect(cacheOf(["issue", "CORE-1", "coverage"])).toBeUndefined();
    expect(cacheOf(["issue", "CORE-1", "references"])).toBeUndefined();

    const client = new QueryClient();
    client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"], {
      ...fixture,
      priority: 1,
      referenced_by_count: null,
      resolved_priority: 1,
    });
    expect(
      cachedLook(client, { field: "priority", issueKey: fixture.key, value: 0 })?.fields.priority
    ).toBe(1);

    seedThreeEntries(client, { priority: 2, resolved_priority: 2 });
    const showing = [
      {
        field: "priority" as const,
        issueKey: fixture.key,
        look: {
          fields: { priority: 0 as const, priority_from: null, resolved_priority: 0 as const },
        },
      },
    ];
    for (const [key, expectedCount] of [
      [["issue", fixture.key], 11],
      [["issue", fixture.key, "page", "stored"], null],
      [["issue", fixture.key, "page", "stored_or_live"], 22],
    ] as const) {
      const before = client.getQueryData<IssueDetails>(key);
      const after = shownOn(client, key, before, showing) as IssueDetails;
      expect(after.priority).toBe(0);
      expect(after.referenced_by_count).toBe(expectedCount);
      expect(answeredLooks(key, after).get(fixture.key)?.fields.priority).toBe(0);
    }
  });

  test("event-refresh cachedIssueDocumentIds finds documents cached only in a page entry", () => {
    const client = new QueryClient();
    const docId = "art-spec-page-only";
    client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"], {
      ...fixture,
      artifacts: [{ ...specArtifact, id: docId }],
      referenced_by_count: 7,
    });
    client.setQueryData(["references", "questions", docId], { document: docId, questions: [] });

    refreshQueries(
      client,
      unknownEventTargets({
        issue_key: fixture.key,
        payload: {},
        type: "future.issue_document_event",
      })
    );
    expect(client.getQueryState(["references", "questions", docId])?.isInvalidated).toBe(true);
  });

  test("the Inbox's thread body sends no referenced_by_count parameter of any value", async () => {
    const issueReads: URL[] = [];
    answerRequests(
      http.get("/api/v1/issues/:key", ({ request }) => {
        issueReads.push(new URL(request.url));
        return Response.json(fixture);
      })
    );
    const getComment = spyOn(api, "getComment").mockImplementation(async (id) => ({
      comment: { ...comment, id },
      replies: [],
    }));
    const listIssueMessages = spyOn(api, "listIssueMessages").mockResolvedValue([]);
    const onIssue = { issue: { key: fixture.key, title: fixture.title } };

    try {
      for (const thread of [
        replyRow("comment-1", onIssue),
        replyRow("message-1", {
          ...onIssue,
          kind: "message",
          ref: `/issues/${fixture.key}?message=message-1`,
        }),
      ]) {
        const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
        client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
        const readsBefore = issueReads.length;
        render(
          createElement(
            MemoryRouter,
            null,
            createElement(QueryClientProvider, { client }, createElement(ThreadBody, { thread }))
          )
        );
        try {
          await waitFor(() =>
            expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.key).toBe(fixture.key)
          );
          expect(
            issueReads.length,
            `the ${thread.kind} thread body sent no read of ${fixture.key}`
          ).toBeGreaterThan(readsBefore);
          expect(
            client
              .getQueryCache()
              .findAll({ queryKey: ["issue", fixture.key, "page"] })
              .map((query) => query.queryKey),
            `the ${thread.kind} thread body filled an issue page's cache entry`
          ).toEqual([]);
        } finally {
          cleanup();
        }
      }
      expect(
        issueReads
          .filter((url) => url.searchParams.has("referenced_by_count"))
          .map((url) => `${url.pathname}${url.search}`),
        "the Inbox's thread body sent its issue read with a referenced_by_count parameter"
      ).toEqual([]);
    } finally {
      getComment.mockRestore();
      listIssueMessages.mockRestore();
    }
  });

  test("both pages keep their read form while loading and drawing Dashboard and saved-version activity", async () => {
    const issueReads: URL[] = [];
    const savedDocument: Artifact = {
      ...specArtifact,
      id: "artifact-2",
      name: "reading-notes.md",
      primary: false,
      ref_key: `${fixture.key}/reading-notes`,
      slug: "reading-notes",
    };
    const saved: DispatchEvent = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-09-09T01:00:00Z",
      id: 2,
      issue_key: fixture.key,
      notify: false,
      payload: {
        artifact_id: savedDocument.id,
        name: savedDocument.name,
        version: {
          authors: [{ id: "alice", kind: "user" }],
          created_at: "2026-09-09T01:00:00Z",
          named: false,
          number: 2,
          summary: null,
        },
      },
      seq: 2,
      type: "artifact.version",
    };
    let answer = Promise.withResolvers<void>();
    answerRequests(
      http.get("/auth/whoami", () =>
        Response.json({ event_head: "0", kind: "user", login: "alice" })
      ),
      http.get("/api/v1/issues/:key", async ({ request }) => {
        issueReads.push(new URL(request.url));
        await answer.promise;
        return Response.json({ ...fixture, artifact_count: 2, last_seq: 2 });
      }),
      http.get("/api/v1/me/state", () => Response.json({})),
      http.get("/api/v1/me/replies", () =>
        Response.json({ limit: 50, offset: 0, rows: [], total: 0 })
      ),
      http.get("/api/v1/issues/:key/events", () => Response.json([saved])),
      http.get("/api/v1/issues/:key/asks", () => Response.json([])),
      http.get("/api/v1/issues/:key/comments", () => Response.json([])),
      http.get("/api/v1/issues/:key/messages", () => Response.json([])),
      http.get("/api/v1/issues/:key/handoffs", () => Response.json([])),
      http.get("/api/v1/issues/:key/steps", () => Response.json({ issue: fixture.key, tasks: [] })),
      http.get("/api/v1/issues/:key/results", () =>
        Response.json({ checks: [], issue: fixture.key, verification_artifact_id: "" })
      ),
      http.get("/api/*", () =>
        Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 })
      )
    );
    answerIssuePageReads((id) => (id === specArtifact.id ? specArtifact : undefined));
    answerRequests(http.get("/api/v1/issues/:key/artifacts", () => Response.json([savedDocument])));
    const sockets = installFakeLiveSockets();
    try {
      for (const { form, margin, search } of [
        {
          form: "stored_or_live",
          margin: () => screen.findByRole("complementary", { name: /^Review / }),
          search: "",
        },
        {
          form: "stored",
          margin: () => screen.findByTestId("desktop-margin-shell"),
          search: "?issue_page=new",
        },
      ]) {
        for (const surface of ["dashboard", "activity"] as const) {
          const address = `/issues/${fixture.key}/${surface}${search}`;
          issueReads.splice(0);
          answer = Promise.withResolvers<void>();
          const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
          const view = render(
            createElement(
              MemoryRouter,
              { initialEntries: [address] },
              createElement(QueryClientProvider, { client }, createElement(AuthGate))
            )
          );
          const expectPageForm = () => {
            expect(
              issueReads
                .filter((url) => url.searchParams.get("referenced_by_count") !== form)
                .map((url) => `${url.pathname}${url.search}`),
              `${address} read its issue in another form than ${form}`
            ).toEqual([]);
            expect(client.getQueryData(["issue", fixture.key])).toBeUndefined();
          };
          try {
            await screen.findByText("Loading issue…");
            await margin();
            await waitFor(() => {
              const started = client.isFetching({ queryKey: ["issue", fixture.key] });
              expect(started, `${address} started no read of its issue`).toBeGreaterThan(0);
              expect(issueReads.length).toBeGreaterThanOrEqual(started);
            });
            expectPageForm();
            await act(async () => answer.resolve());
            if (surface === "dashboard") {
              expect((await screen.findByTestId("dashboard-waiting-count")).textContent).toBe("0");
              await screen.findByRole("region", { name: "Progress" });
            } else {
              const activity = await screen.findByRole("region", {
                name: form === "stored" ? "History" : "Activity",
              });
              const link = await within(activity).findByRole("link", { name: savedDocument.name });
              expect(link.getAttribute("href")).toBe(
                `/issues/${fixture.key}/artifacts/reading-notes?v=2`
              );
            }
            if (form === "stored") await screen.findByTestId("issue-state-actions");
            await waitFor(() =>
              expect(client.isFetching({ queryKey: ["issue", fixture.key] })).toBe(0)
            );
            expectPageForm();
          } finally {
            view.unmount();
            answer.resolve();
            liveSocketFor(client).close();
            client.clear();
          }
        }
      }
    } finally {
      sockets.restore();
    }
  });
});

test("issue reads keep each form's cache and full or narrowed payload apart", async () => {
  const urls: string[] = [];
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL
  ) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    urls.push(url);
    return new Response(JSON.stringify(fixture), {
      headers: { "content-type": "application/json" },
      status: 200,
    });
  }) as typeof fetch);

  try {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    await client.fetchQuery(issueQuery("CORE-1"));
    await client.fetchQuery(issuePageQuery("CORE-1", "stored"));
    await client.fetchQuery(issuePageQuery("CORE-1", "stored_or_live"));

    expect(urls).toHaveLength(3);
    const parsed = urls.map((raw) => new URL(raw, "http://localhost"));
    expect(parsed[0]?.pathname).toBe("/api/v1/issues/CORE-1");
    expect(parsed[0]?.searchParams.has("referenced_by_count")).toBe(false);
    expect(parsed[1]?.pathname).toBe("/api/v1/issues/CORE-1");
    expect(parsed[1]?.searchParams.get("referenced_by_count")).toBe("stored");
    expect(parsed[2]?.pathname).toBe("/api/v1/issues/CORE-1");
    expect(parsed[2]?.searchParams.get("referenced_by_count")).toBe("stored_or_live");
    expect(parsed[0]?.searchParams.get("artifacts")).toBe("documents");
    expect(parsed[0]?.searchParams.get("versions")).toBe("latest");
    expect(parsed[1]?.searchParams.has("artifacts")).toBe(false);
    expect(parsed[1]?.searchParams.has("versions")).toBe(false);
    expect(parsed[2]?.searchParams.get("artifacts")).toBe("documents");
    expect(parsed[2]?.searchParams.get("versions")).toBe("latest");
    expect(client.getQueryData<IssueDetails>(["issue", "CORE-1"])).toEqual(fixture);
    expect(client.getQueryData<IssueDetails>(["issue", "CORE-1", "page", "stored"])).toEqual(
      fixture
    );
    expect(
      client.getQueryData<IssueDetails>(["issue", "CORE-1", "page", "stored_or_live"])
    ).toEqual(fixture);
  } finally {
    fetchSpy.mockRestore();
  }
});
