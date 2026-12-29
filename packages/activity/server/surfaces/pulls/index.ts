import { z } from "zod";
import { timestampSchema } from "../../../shared/contract";
import { defineRoute, HttpError, type RouteContext } from "../../http";
import { surfacePreparation } from "../../model";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import { iso, markSurfaceAge, type SelectionRead } from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import {
  type PullsDetail,
  type PullsList,
  pullDetailViewSchema,
  pullOrderSchema,
  pullRepoSchema,
  pullSortLabels,
  pullSortSchema,
  pullStateSchema,
  pullsDetailSchema,
  pullsListSchema,
} from "./contract";
import {
  detail,
  type EventPosition,
  type Filters,
  type ListPosition,
  list,
  pullEvent,
  pulledCut,
  pullRow,
} from "./read";
import { pullsHistoryRevision, pullsSurface } from "./schema";

export { migrations } from "./schema";
export { refresh } from "./storage";

const listPosition = z.tuple([
  z.union([z.int(), z.string(), z.null()]),
  pullRepoSchema,
  z.int().positive(),
]);
const eventPosition = z.tuple([z.union([z.literal(0), z.literal(1)]), z.int(), identifier]);
const numberParameter = z
  .string()
  .regex(/^[1-9]\d*$/)
  .refine((value) => Number.isSafeInteger(Number(value)));

const observedParameter = {
  name: "observedAt",
  description:
    "Count only receipts the store received at or before this UTC time. The default is the observation time of the saved data.",
};

function observation(url: URL, read: SelectionRead) {
  const requested = param(url, "observedAt", timestampSchema);
  const observed = requested === undefined ? read.observedAt : Date.parse(requested);
  if (observed > read.observedAt)
    throw new HttpError(
      400,
      "invalid_observation",
      `The observation time must be at or before ${iso(read.observedAt)}.`
    );
  return observed;
}

export function routes({ model }: Pick<SurfaceDependencies, "model">) {
  function pullsList(context: RouteContext): PullsList {
    const { url } = context;
    const filters: Filters = {
      q: (param(url, "q", z.string().max(256)) ?? "").trim().toLowerCase(),
      state: pullStateSchema.optional().parse(param(url, "state", pullStateSchema)),
      sort: pullSortSchema.parse(param(url, "sort", pullSortSchema) ?? "reviews"),
      order: pullOrderSchema.parse(param(url, "order", pullOrderSchema) ?? "desc"),
    };
    const identifiers = [
      filters.q,
      filters.state ?? "",
      filters.sort,
      filters.order,
      url.searchParams.get("observedAt") ?? "",
    ];
    return withPage(
      model,
      context,
      listPosition,
      identifiers,
      ({ read, after, page }) => {
        const observed = observation(url, read);
        const result = list(model.db, read, observed, pulledCut(model.db), filters, after);
        const { rows, next } = page(
          result.rows,
          (row): ListPosition => [row.sortKey, row.repo, row.number],
          pullRow
        );
        return {
          receipt: markSurfaceAge(result.receipt, surfacePreparation(model.db, pullsSurface)),
          observedAt: iso(observed),
          total: result.total,
          behind: result.behind,
          rows,
          next,
        };
      },
      param(url, "generation", identifier),
      { name: pullsSurface, revision: () => pullsHistoryRevision(model.db) }
    );
  }

  function pullDetail(context: RouteContext): PullsDetail {
    const { url } = context;
    const pull = {
      repo: param(url, "repo", pullRepoSchema, true).toLowerCase(),
      number: Number(param(url, "number", numberParameter, true)),
    };
    const view = pullDetailViewSchema.parse(param(url, "view", pullDetailViewSchema) ?? "all");
    return withPage(
      model,
      context,
      eventPosition,
      [pull.repo, String(pull.number), url.searchParams.get("observedAt") ?? "", view],
      ({ read, after, page }) => {
        const observed = observation(url, read);
        const result = detail(model.db, read, observed, pulledCut(model.db), pull, view, after);
        const { rows, next } = page(
          result.events,
          (row): EventPosition => [row.undated, row.timeline, row.id],
          pullEvent
        );
        return {
          receipt: markSurfaceAge(result.receipt, surfacePreparation(model.db, pullsSurface)),
          observedAt: iso(observed),
          behind: result.behind,
          pull: result.pull,
          events: rows,
          next,
        };
      },
      param(url, "generation", identifier, true),
      { name: pullsSurface, revision: () => pullsHistoryRevision(model.db) }
    );
  }

  return [
    defineRoute({
      path: "/api/pulls",
      summary: "List the pull requests credited to issues in the selection.",
      schema: pullsListSchema,
      parameters: [
        cursorParameter,
        { name: "generation", description: "The generation from the first page." },
        observedParameter,
        {
          name: "q",
          description:
            "Find text in the pull request title, repository and number, or credited issue key.",
        },
        {
          name: "state",
          description: `Show one pull request state: ${pullStateSchema.options.join(", ")}.`,
        },
        {
          name: "sort",
          description: `Sort key: ${pullSortSchema.options
            .map((value) => `${value} (${pullSortLabels[value].toLowerCase()})`)
            .join(", ")}. The default is reviews.`,
        },
        { name: "order", description: "Sort order: asc or desc. The default is desc." },
      ],
      handle: pullsList,
    }),
    defineRoute({
      path: "/api/pulls/detail",
      summary:
        "Read the recorded events of one pull request credited to an issue in the selection.",
      schema: pullsDetailSchema,
      parameters: [
        cursorParameter,
        { name: "generation", required: true, description: "The generation from the list." },
        observedParameter,
        { name: "repo", required: true, description: "The repository owner and name." },
        { name: "number", required: true, description: "The pull request number." },
        {
          name: "view",
          description:
            "The events to list: all (the default), or findings: change requests, failed or timed-out workflow attempts and jobs, and the queue actions of a kind that holds a pull request.",
        },
      ],
      handle: pullDetail,
    }),
  ];
}
