import { jest } from "bun:test";
import type { IssueSummary, UserState } from "@legion/contracts";
import { act } from "@testing-library/react";
import { http } from "msw";
import { ApiError } from "../api/client";
import { type IntersectionControl, installIntersectionObserver } from "./intersection-observer";
import { issueListAnswer } from "./issue-list-answers";
import { answerRequests } from "./network";

interface ListOptions {
  readonly project?: readonly string[];
  readonly label?: readonly string[];
}

const EVERY_CARD_PX = 100_000;

export function installBoardViewport(): IntersectionControl {
  const { innerHeight } = window;
  window.innerHeight = EVERY_CARD_PX;
  const control = installIntersectionObserver((target) =>
    target.hasAttribute("data-board-column") ? {} : undefined
  );
  return {
    ...control,
    restore: () => {
      control.restore();
      window.innerHeight = innerHeight;
    },
  };
}

export function showColumnEnd(column: HTMLElement): void {
  const last = [...column.querySelectorAll<HTMLElement>("[data-window-row]")].at(-1);
  if (last === undefined) throw new Error("the column drew no card");
  last.getBoundingClientRect = () => new DOMRect(0, 0, 288, 96);
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
}

export function cardBehind(params: URLSearchParams): string | undefined {
  const token = params.get("page_token");
  return token === null ? undefined : (JSON.parse(token) as IssueSummary).key;
}

export type BoardFixtureIssue = IssueSummary & { readonly holder_state?: "gone" | "live" };

export function answerBoardReads(initial: BoardFixtureIssue[], state: UserState = {}) {
  const list = jest.fn(async (options: ListOptions = {}) => {
    const labels = options.label ?? [];
    return initial.filter((issue) => labels.every((label) => issue.labels?.includes(label)));
  });
  const requests: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v2/projects/:key/labels", () =>
      Response.json({ labels: [...new Set(initial.flatMap((issue) => issue.labels ?? []))].sort() })
    ),
    http.get("/api/v2/issues", async ({ request }) => {
      const params = new URL(request.url).searchParams;
      requests.push(params);
      const labels = params.getAll("label");
      let rows: BoardFixtureIssue[];
      try {
        rows = await list({
          project: params.getAll("project"),
          ...(labels.length === 0 ? {} : { label: labels }),
        });
      } catch (error) {
        if (!(error instanceof ApiError)) throw error;
        return Response.json({ code: error.code, error: error.message }, { status: error.status });
      }
      const matching = rows
        .filter(
          (issue) =>
            (params.get("unread") !== "true" ||
              issue.last_seq > (state[issue.key]?.last_read_seq ?? 0)) &&
            (params.get("roots") !== "true" || issue.parent === null) &&
            (params.get("open_asks") !== "true" || issue.open_asks > 0) &&
            (params.get("claim") !== "takeable" ||
              issue.claim === null ||
              issue.holder_state === "gone")
        )
        .map((issue) => ({
          ...issue,
          resolved_priority: issue.priority ?? issue.resolved_priority,
        }));
      return Response.json(issueListAnswer(matching, request.url));
    })
  );
  return { list, requests };
}
