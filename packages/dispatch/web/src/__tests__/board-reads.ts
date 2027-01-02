import { jest } from "bun:test";
import type { UserState } from "@legion/contracts";
import { act } from "@testing-library/react";
import { http } from "msw";
import type { IssueSummary } from "../api/types";
import { ApiError } from "../api/client";
import { type IntersectionControl, installIntersectionObserver } from "./intersection-observer";
import { answerRequests } from "./network";

interface ListOptions {
  readonly project?: string;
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

export type BoardFixtureIssue = IssueSummary & { readonly holder_state?: "gone" | "live" };

export function answerBoardReads(initial: BoardFixtureIssue[], state: UserState = {}) {
  const list = jest.fn(async (options: ListOptions = {}) => {
    const labels = options.label ?? [];
    return initial.filter((issue) => labels.every((label) => issue.labels?.includes(label)));
  });
  const requests: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v2/issues", () => Response.json({ items: [], limit: 1, offset: 0, total: 0 })),
    http.get("/api/v2/projects/:key/labels", () =>
      Response.json({ labels: [...new Set(initial.flatMap((issue) => issue.labels ?? []))].sort() })
    ),
    http.get("/api/v2/projects/:key/issues", async ({ params: path, request }) => {
      const params = new URL(request.url).searchParams;
      requests.push(params);
      const project = String(path.key);
      const labels = params.getAll("label");
      let rows: BoardFixtureIssue[];
      try {
        rows = await list({ project, ...(labels.length === 0 ? {} : { label: labels }) });
      } catch (error) {
        if (!(error instanceof ApiError)) throw error;
        return Response.json({ code: error.code, error: error.message }, { status: error.status });
      }
      const statuses = params.getAll("status");
      const priorities = params.getAll("priority");
      const query = params.get("q")?.toLowerCase() ?? "";
      const matching = rows.filter(
        (issue) =>
          (statuses.length === 0 || statuses.includes(issue.status)) &&
          (priorities.length === 0 ||
            priorities.includes(String(issue.priority ?? issue.resolved_priority ?? "none"))) &&
          (params.get("unread") !== "true" ||
            issue.last_seq > (state[issue.key]?.last_read_seq ?? 0)) &&
          (query === "" ||
            issue.key.toLowerCase().includes(query) ||
            issue.title.toLowerCase().includes(query)) &&
          (params.get("roots") !== "true" || issue.parent === null) &&
          (params.get("open_asks") !== "true" || issue.open_asks > 0) &&
          (params.get("claim") !== "takeable" ||
            issue.claim === null ||
            issue.holder_state === "gone")
      );
      const limit = Number(params.get("limit") ?? 50);
      const offset = Number(params.get("offset") ?? 0);
      return Response.json({
        items: matching.slice(offset, offset + limit),
        total: matching.length,
        limit,
        offset,
      });
    })
  );
  return { list, requests };
}
