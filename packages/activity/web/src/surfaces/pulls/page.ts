import type { z } from "zod";
import {
  type PullRow,
  type PullSort,
  pullOrderSchema,
  pullRepoSchema,
  pullSortSchema,
  pullStateSchema,
} from "../../../../server/surfaces/pulls/contract";
import { timestampSchema } from "../../../../shared/contract";
import type { SurfaceQueryParameter } from "../../surface";

export type Order = z.infer<typeof pullOrderSchema>;
export type StateFilter = PullRow["state"] | "all";
export type PullTarget = Pick<PullRow, "repo" | "number">;

export interface Page {
  pull: PullTarget | undefined;
  observedAt: string | undefined;
  q: string;
  state: StateFilter;
  sort: PullSort;
  order: Order;
}

/** The open pull request belongs to one scope; the cutoff and list settings carry over. */
export const pageFields = [
  { name: "pull", resetOnScopeChange: true },
  { name: "observedAt" },
  { name: "q" },
  { name: "state" },
  { name: "sort" },
  { name: "order" },
] as const satisfies readonly SurfaceQueryParameter[];

export const defaultPage: Page = {
  pull: undefined,
  observedAt: undefined,
  q: "",
  state: "all",
  sort: "reviews",
  order: "desc",
};

const pullPattern = /^(.+)#([1-9]\d*)$/;

export function pullKey(pull: PullTarget) {
  return `${pull.repo}#${pull.number}`;
}

function readPull(value: string | null): PullTarget | undefined {
  const match = value === null ? null : pullPattern.exec(value);
  const repo = pullRepoSchema.safeParse(match?.[1]);
  return match && repo.success ? { repo: repo.data, number: Number(match[2]) } : undefined;
}

/** Any value the server would refuse reads as the default, so a hand-edited link still opens. */
export function readPage(params: URLSearchParams): Page {
  const state = pullStateSchema.safeParse(params.get("state"));
  const sort = pullSortSchema.safeParse(params.get("sort"));
  const order = pullOrderSchema.safeParse(params.get("order"));
  const observedAt = timestampSchema.safeParse(params.get("observedAt"));
  return {
    pull: readPull(params.get("pull")),
    observedAt: observedAt.success ? observedAt.data : undefined,
    q: params.get("q")?.trim() ?? "",
    state: state.success ? state.data : defaultPage.state,
    sort: sort.success ? sort.data : defaultPage.sort,
    order: order.success ? order.data : defaultPage.order,
  };
}

/** Defaults stay out of the address so a plain link stays short. */
export function writePage(page: Page): URLSearchParams {
  const params = new URLSearchParams();
  if (page.q) params.set("q", page.q);
  if (page.state !== defaultPage.state) params.set("state", page.state);
  if (page.sort !== defaultPage.sort) params.set("sort", page.sort);
  if (page.order !== defaultPage.order) params.set("order", page.order);
  if (page.observedAt) params.set("observedAt", page.observedAt);
  if (page.pull) params.set("pull", pullKey(page.pull));
  return params;
}
