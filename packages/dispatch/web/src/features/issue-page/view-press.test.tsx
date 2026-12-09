import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { api } from "../../api/client";
import { artifactBlocksQuery, issueAsksQuery } from "../../api/queries";
import type { IssueAskRow } from "../../api/types";
import { issueDecisionsOutlineQuery } from "../doc/spec-marks";
import { issueAsk } from "../inbox/inbox-fixture";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import {
  entryOf,
  issueDetails,
  personDecision,
  SPEC_DOCUMENT,
} from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import type { TreeAsk } from "./issue-tree";
import { readComment } from "./outline-fixtures";
import { useAskOutline, useFocusBranch } from "./outline-request";
import { PRESET_NAMES, type Preset } from "./page-words";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { ViewRowSlot } from "./slots/view-row";
import { issueCommentsQuery } from "./useIssueTree";
import { useViewPress } from "./view-reads";
import { spyTreeReads } from "./view-reads-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

for (const width of [DESKTOP_WIDTH, PHONE_WIDTH]) {
  for (const to of ["conversation", "decisions"] as const) {
    for (const state of [
      "empty",
      "question",
      "answered",
      "folded",
      "opening",
      "nonhuman",
    ] as const) {
      test(`${to} prefetches owner replies only for a person's mounted thread mark (${state}, ${width}px)`, async () => {
        const restoreViewport = stubViewport(width);
        const reading = state === "folded" || state === "opening";
        const issue = reading
          ? issueDetails()
          : { ...issueDetails(), artifacts: [], primary_artifact_id: "" };
        const answered = state !== "empty" && state !== "question";
        const ask: TreeAsk = {
          ...issueAsk({
            created_at: "2026-11-05T02:00:00Z",
            issue_key: issue.key,
            kind: "question",
            state: answered ? "answered" : "open",
          }),
          answer: answered
            ? { at: "2026-11-10T12:00:00Z", selected: [], text: "Keep it.", user: "alice" }
            : null,
        };
        const reads = spyTreeReads({
          asks: state === "empty" ? [] : [ask],
          comments: state === "folded" ? [readComment("preceding-comment", 1)] : [],
        });
        const marks = spyOn(api, "getIssueEventMarks").mockResolvedValue([]);
        const replies = spyOn(api, "listMyReplies").mockResolvedValue({
          as_of: "2026-11-10T12:00:00Z",
          limit: 200,
          offset: 0,
          rows: [],
          total: 0,
        });
        const client = new QueryClient({
          defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
        });
        client.setQueryData(["whoami"], {
          kind: state === "nonhuman" ? "session" : "user",
          login: "alice",
        });
        // The answer is the thread's newest write. Its agent reading makes the ask a
        // folded branch, but is not itself a reply or a thread mark.
        client.setQueryData(issueDecisionsOutlineQuery(issue.key, true).queryKey, {
          entries: reading
            ? [
                {
                  ...entryOf(personDecision(ask.id)),
                  readings: [
                    {
                      artifact_id: SPEC_DOCUMENT.id,
                      authored_by: ask.author,
                      block_id: "agent-reading",
                      node: { id: `${SPEC_DOCUMENT.ref_key}#agent-reading`, kind: "block" },
                      text: "The agent's reading.",
                    },
                  ],
                },
              ]
            : [],
        });
        if (reading) {
          client.setQueryData(artifactBlocksQuery(SPEC_DOCUMENT.id).queryKey, [
            {
              attributes: [],
              from: 0,
              id: "agent-reading",
              references: { asks: 0, comments: 0 },
              to: 1,
              token: "agent-reading",
              type: "reading",
            },
          ]);
        }
        const hook = renderHook(() => useViewPress(issue), {
          wrapper: ({ children }: { children: ReactNode }) => (
            <QueryClientProvider client={client}>{children}</QueryClientProvider>
          ),
        });
        try {
          await act(async () => {
            hook.result.current(to);
            expect(marks.mock.calls).toEqual(
              to === "conversation" ? [[issue.key, { limit: 1, order: "desc" }]] : []
            );
          });
          await waitFor(() => expect(client.isFetching()).toBe(0));
          expect(replies.mock.calls).toEqual(
            state === "answered" ||
              state === "opening" ||
              (state === "folded" && to === "decisions")
              ? [[{ issue: issue.key, limit: 200 }]]
              : []
          );
        } finally {
          hook.unmount();
          client.clear();
          reads.restore();
          marks.mockRestore();
          replies.mockRestore();
          restoreViewport();
        }
      });
    }
  }
}

for (const width of [DESKTOP_WIDTH, PHONE_WIDTH]) {
  for (const marked of ["inside", "outside"] as const) {
    test(`a Conversation press keeps Focus branch and reads replies only for marks inside it (${marked}, ${width}px)`, async () => {
      const restoreViewport = stubViewport(width);
      const issue = { ...issueDetails(), artifacts: [], primary_artifact_id: "" };
      const quiet = readComment("retained-branch", 1);
      const ask: IssueAskRow = {
        ...issueAsk({ issue_key: issue.key, kind: "question", state: "answered" }),
        answer: {
          at: "2026-11-10T12:00:00Z",
          selected: [],
          text: "Keep it.",
          user: "alice",
        },
      };
      const reads = spyTreeReads({ comments: [quiet] });
      const marks = spyOn(api, "getIssueEventMarks").mockResolvedValue([]);
      const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
      const replies = spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-11-10T12:00:00Z",
        limit: 200,
        offset: 0,
        rows: [],
        total: 0,
      });
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      });
      client.setQueryData(["whoami"], { kind: "user", login: "alice" });

      function FocusBranch(): ReactNode {
        const [on, setOn] = useFocusBranch();
        const request = useAskOutline();
        return (
          <button
            aria-pressed={on}
            onClick={() => {
              setOn(true);
              request(quiet.id, true);
            }}
            type="button"
          >
            Focus retained branch
          </button>
        );
      }

      function Page(): ReactNode {
        const route = parseIssuePath(useLocation().pathname) ?? { key: issue.key, kind: "issue" };
        return (
          <ProvidersSlot issue={issue} route={route}>
            <FocusBranch />
            <ViewRowSlot issue={issue} route={route} />
            {route.kind === "conversation" ? <StageSlot issue={issue} route={route} /> : null}
          </ProvidersSlot>
        );
      }

      const view = render(
        <MemoryRouter initialEntries={[presetPath(issue.key, "conversation")]}>
          <QueryClientProvider client={client}>
            <KeymapProvider>
              <Page />
            </KeymapProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      const user = userEvent.setup();
      const chooseView = async (preset: Preset): Promise<void> => {
        if (width === PHONE_WIDTH) {
          await user.click(view.getByRole("button", { name: /^(Conversation|Plan)\b/ }));
          const choice = view.getByRole("radio", {
            name: new RegExp(`^${PRESET_NAMES[preset]}\\b`),
          });
          await user.click(choice.closest("label") ?? choice);
        } else {
          await user.click(view.getByRole("button", { name: PRESET_NAMES[preset] }));
        }
      };
      try {
        await view.findByText(quiet.body);
        await waitFor(() => expect(client.isFetching()).toBe(0));
        await user.click(view.getByRole("button", { name: "Focus retained branch" }));
        await waitFor(() =>
          expect(view.container.querySelector(`[data-crumb="${issue.key}"]`)).not.toBeNull()
        );
        await chooseView("plan");
        await waitFor(() => expect(view.queryByRole("tree", { name: "Issue tree" })).toBeNull());
        // New conversation content arrives while another view is drawn. Focus branch stays
        // on the comment selected before the view press, not on the new marked thread.
        act(() => {
          if (marked === "inside") {
            client.setQueryData(issueCommentsQuery(issue.key).queryKey, [
              quiet,
              readComment("inside-reply", 2, quiet.id),
            ]);
          } else {
            client.setQueryData(issueAsksQuery(issue.key).queryKey, [ask]);
          }
        });
        await chooseView("conversation");
        await view.findByRole("tree", { name: "Issue tree" });
        await waitFor(() => expect(client.isFetching()).toBe(0));
        expect(view.getByRole("button", { name: "Focus retained branch" })).toHaveAttribute(
          "aria-pressed",
          "true"
        );
        expect(view.container.querySelector(`[data-crumb="${issue.key}"]`)).not.toBeNull();
        expect(view.queryByText(ask.question)).toBeNull();
        if (marked === "inside") {
          expect(view.getByText("The words of inside-reply.")).toBeInTheDocument();
          expect(view.container.querySelector(`[data-thread-read="${quiet.id}"]`)).not.toBeNull();
        } else {
          expect(view.container.querySelector("[data-thread-read]")).toBeNull();
        }
        expect(
          replies.mock.calls.filter(
            ([options]) => options?.issue === issue.key && options.limit === 200
          )
        ).toEqual(marked === "inside" ? [[{ issue: issue.key, limit: 200 }]] : []);
      } finally {
        view.unmount();
        client.clear();
        reads.restore();
        marks.mockRestore();
        names.mockRestore();
        replies.mockRestore();
        restoreViewport();
      }
    });
  }
}
