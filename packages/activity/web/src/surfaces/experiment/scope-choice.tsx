import { useQuery } from "@tanstack/react-query";
import { type KeyboardEvent, useState } from "react";
import {
  secondaryButtonCompact,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import { projectKeySchema, type Scope, type Selection } from "../../../../shared/contract";
import { experimentCollectionSchema } from "../../../../shared/experiment-api";
import { readActivityResponse, untilWarm } from "../../api";
import { LoadError } from "../../receipt";
import { windowTime } from "./answer-time";
import { v2, windowQuery } from "./item-query";

type LabelScope = Extract<Scope, { kind: "label" }>;

const listLimit = 50;
const count = new Intl.NumberFormat();
const sentence = (text: string) => (text.endsWith(".") ? text : `${text}.`);

export function ExperimentList({
  project,
  listWindow,
  choose,
}: {
  project: string;
  listWindow: Selection["window"];
  choose: (scope: LabelScope) => void;
}) {
  const [page, setPage] = useState<{ offset: number; window: Selection["window"] }>({
    offset: 0,
    window: listWindow,
  });
  const query = useQuery({
    queryKey: ["experiment-collection", project, page],
    queryFn: async ({ signal }) => {
      const params = windowQuery(page.window, Date.now());
      params.set("limit", String(listLimit));
      params.set("offset", String(page.offset));
      const path = `${v2}/projects/${encodeURIComponent(project)}/activity/experiments`;
      return readActivityResponse(
        await untilWarm(`${path}?${params}`, { signal }),
        experimentCollectionSchema,
        "The server returned an invalid experiment list.",
        signal
      );
    },
    retry: false,
  });
  if (!query.data)
    return query.error ? (
      <LoadError error={query.error} reload={() => query.refetch()} />
    ) : (
      <p role="status" className="loading">
        Loading experiments…
      </p>
    );
  const { items, total, total_unknown: totalUnknown, limit, offset, window: answered } = query.data;
  const lastStart = total === null ? null : Math.max(0, Math.floor((total - 1) / limit) * limit);
  const more = total === null ? items.length === limit : offset + limit < total;
  const back = Math.max(0, offset - limit);
  const move = (to: number) => setPage({ offset: to, window: answered });
  return (
    <section className="grid min-w-0 gap-2" aria-labelledby="experiment-choose">
      <h3 id="experiment-choose" className="text-sm font-semibold">
        Experiments of {project}
      </h3>
      <p className={`text-xs ${textSecondaryOnSurface}`}>
        Labels with sessions from {windowTime(answered.from)} to {windowTime(answered.to)} UTC
      </p>
      {totalUnknown !== null && (
        <p className={textSecondaryOnSurface}>
          {sentence(`How many experiments the list holds is unknown: ${totalUnknown.detail}`)}
        </p>
      )}
      {items.length === 0 ? (
        <p className={textSecondaryOnSurface}>
          {total === 0
            ? "No experiment has sessions in this window."
            : total === null
              ? "This page lists no experiment."
              : `This page starts past the end of the list, which now holds ${count.format(total)} experiments.`}
        </p>
      ) : (
        <ul className="grid max-h-72 gap-1 overflow-y-auto">
          {items.map((item) => (
            <li key={item.label} className="flex flex-wrap items-center gap-x-3 gap-y-1">
              {item.experiment === null ? (
                <span className={textSecondaryOnSurface}>
                  {item.label}: this label names no experiment ID, so it cannot be opened.
                </span>
              ) : (
                <button
                  type="button"
                  className={secondaryButtonCompact}
                  onClick={() => choose({ kind: "label", project, label: item.label })}
                >
                  {item.label}
                </button>
              )}
              <span className={`text-sm tabular-nums ${textSecondaryOnSurface}`}>
                {item.sessions === null
                  ? sentence(`Sessions unknown: ${item.sessions_unknown}`)
                  : `${count.format(item.sessions)} session${item.sessions === 1 ? "" : "s"}`}
              </span>
            </li>
          ))}
        </ul>
      )}
      {(offset > 0 || items.length > 0) && (
        <div className="flex flex-wrap items-center gap-3 text-sm">
          <button
            type="button"
            className={secondaryButtonCompact}
            disabled={offset === 0}
            onClick={() => move(lastStart === null ? back : Math.min(lastStart, back))}
          >
            Previous
          </button>
          {items.length > 0 && (
            <span className={`tabular-nums ${textSecondaryOnSurface}`}>
              {count.format(offset + 1)}–{count.format(offset + items.length)}
              {total === null ? "" : ` of ${count.format(total)}`}
            </span>
          )}
          <button
            type="button"
            className={secondaryButtonCompact}
            disabled={!more}
            onClick={() => move(offset + limit)}
          >
            Next
          </button>
        </div>
      )}
    </section>
  );
}

export function ExperimentScopeChoice({
  scope,
  window,
  choose,
}: {
  scope: Scope;
  window: Selection["window"];
  choose: (scope: LabelScope) => void;
}) {
  const initial = scope.kind === "project" || scope.kind === "label" ? scope.project : "";
  const [value, setValue] = useState(initial);
  const [project, setProject] = useState(initial === "" ? null : initial);
  const [error, setError] = useState("");
  function list() {
    const key = value.trim().toUpperCase();
    if (!projectKeySchema.safeParse(key).success)
      return setError("Give a project key, such as CORE.");
    setError("");
    setProject(key);
  }
  return (
    <div className="grid gap-2" data-scope-choice="experiments">
      <span className="flex items-end gap-2">
        <label className="grid flex-1 gap-1">
          Project whose experiment labels to list
          <input
            value={value}
            onChange={(event) => setValue(event.target.value)}
            onKeyDown={(event: KeyboardEvent) => {
              if (event.key !== "Enter") return;
              event.preventDefault();
              list();
            }}
            autoComplete="off"
            placeholder="CORE"
          />
        </label>
        <button type="button" className={secondaryButtonCompact} onClick={list}>
          List
        </button>
      </span>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {project !== null && (
        <ExperimentList
          key={JSON.stringify([project, window])}
          project={project}
          listWindow={window}
          choose={choose}
        />
      )}
    </div>
  );
}
