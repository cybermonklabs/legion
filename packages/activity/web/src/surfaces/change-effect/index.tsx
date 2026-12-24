import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import {
  type EffectMerge,
  type EffectResponse,
  effectMarkerParameters,
} from "../../../../server/surfaces/change-effect/contract";
import { ActivityReadError } from "../../api";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { type EffectRequest, readCases, readEffect, readMerge } from "./api";
import { EffectEditor } from "./editor";
import { draftFromInput, type EffectRoute, markerDraft, readEffectRoute } from "./form";
import { EffectResult } from "./result";

type Comparison =
  | { state: "idle" }
  | { state: "pending"; request: EffectRequest; focus: boolean }
  | {
      state: "ready";
      request: EffectRequest;
      result: EffectResponse;
      focus: boolean;
      caseId: string | null;
      rechecks: number;
    }
  | { state: "failed"; message: string; focus: boolean };

// The server checks each run's revision against GitHub in the background and answers from its
// cache on the next request, so the page asks again until every attempt is checked.
const recheckMs = 3_000;
const maxRechecks = 40;

function mergeNotice(
  number: string,
  merge: { isPending: boolean; data?: EffectMerge; error: unknown }
): string {
  if (merge.isPending) return `Finding the merge of pull request #${number}…`;
  if (merge.data) {
    const runs = merge.data.workflows.length;
    if (runs === 1) {
      return `The revision, destination and workflow come from the merge of pull request #${number}. Check them and enter the criteria.`;
    }
    const source = `The revision and destination come from the merge of pull request #${number}.`;
    return runs === 0
      ? `${source} The store has no push workflow on that revision yet. Enter the workflow and the criteria.`
      : `${source} Choose one of the ${runs} workflows that ran on that revision, then enter the criteria.`;
  }
  return merge.error instanceof ActivityReadError &&
    merge.error.code === "change_effect_merge_not_found"
    ? `The store has no merge record for pull request #${number}. Enter the Git revision.`
    : `The merge of pull request #${number} could not load. Enter the Git revision.`;
}

function Workspace({ entry, openCase }: { entry: EffectRoute; openCase: (id: string) => void }) {
  const { repository, number, revision } = entry.draft;
  const lookup = entry.caseId === null && repository && number && !revision;
  const [editor, setEditor] = useState(() => ({
    draft: markerDraft(entry.draft, null, Date.now()),
    revision: 0,
  }));
  const [editorOpen, setEditorOpen] = useState(entry.caseId === null);
  const [comparison, setComparison] = useState<Comparison>(() =>
    entry.caseId === null
      ? { state: "idle" }
      : { state: "pending", request: { case: entry.caseId }, focus: false }
  );
  const cases = useQuery({
    queryKey: ["change-effect-cases"],
    queryFn: ({ signal }) => readCases(signal),
  });
  const merge = useQuery({
    queryKey: ["change-effect-merge", repository, number],
    queryFn: ({ signal }) => readMerge(repository ?? "", number ?? "", signal),
    enabled: Boolean(lookup),
    retry: false,
  });
  const heading = useRef<HTMLHeadingElement>(null);
  const error = useRef<HTMLParagraphElement>(null);
  const pending = comparison.state === "pending";

  useEffect(() => {
    if (comparison.state !== "pending") return;
    const controller = new AbortController();
    const { request, focus } = comparison;
    void readEffect(request, controller.signal).then(
      (result) => {
        if (controller.signal.aborted) return;
        if ("case" in request) {
          setEditor((current) => ({
            draft: draftFromInput(result.input),
            revision: current.revision + 1,
          }));
        }
        setEditorOpen(false);
        setComparison({
          state: "ready",
          request,
          result,
          focus,
          caseId: "case" in request ? request.case : null,
          rechecks: 0,
        });
      },
      (cause: unknown) => {
        if (controller.signal.aborted) return;
        setEditorOpen(true);
        setComparison({
          state: "failed",
          message: cause instanceof Error ? cause.message : "The comparison failed.",
          focus,
        });
      }
    );
    return () => controller.abort();
  }, [comparison]);

  useEffect(() => {
    if (comparison.state !== "ready") return;
    const { request, result, rechecks } = comparison;
    if ((result.containment?.unchecked ?? 0) === 0 || rechecks >= maxRechecks) return;
    const controller = new AbortController();
    const timer = setTimeout(() => {
      void readEffect(request, controller.signal).then(
        (next) => {
          if (controller.signal.aborted) return;
          setComparison((current) =>
            current.state === "ready" && current.request === request
              ? { ...current, result: next, focus: false, rechecks: current.rechecks + 1 }
              : current
          );
        },
        () => undefined
      );
    }, recheckMs);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [comparison]);

  useEffect(() => {
    if (!merge.data) return;
    const found = merge.data;
    setEditor((current) => ({
      draft: markerDraft(entry.draft, found, Date.now()),
      revision: current.revision + 1,
    }));
  }, [entry.draft, merge.data]);

  useEffect(() => {
    if (comparison.state === "ready" && comparison.focus) heading.current?.focus();
    if (comparison.state === "failed" && comparison.focus) error.current?.focus();
  }, [comparison]);

  function run(request: EffectRequest) {
    setComparison({ state: "pending", request, focus: true });
  }

  const caseNote =
    comparison.state === "ready"
      ? cases.data?.rows.find(({ id }) => id === comparison.caseId)?.note
      : undefined;
  return (
    <main className="mx-auto grid min-w-0 max-w-7xl gap-4 px-4 py-5 sm:px-8 sm:py-7">
      <header className="min-w-0">
        <h1 className="text-2xl font-semibold tracking-tight">Change effect</h1>
        <p className="mt-1 max-w-2xl text-text-muted">
          Compare the same measure before and after a merge or deployment. The comparison uses the
          exact repository, not the issue scope or time window in the navigation bar.
        </p>
      </header>

      {cases.data && cases.data.rows.length > 0 && (
        <section>
          <h2 className="mb-1 text-sm font-semibold">Historical cases</h2>
          <ul className="grid gap-2 sm:grid-cols-2">
            {cases.data.rows.map(({ id, label, note }) => (
              <li
                key={id}
                className="flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-lg border border-border bg-surface p-3"
              >
                <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                  <p className="font-medium">{label}</p>
                  {note && <p className="mt-1 text-sm text-text-muted">{note}</p>}
                </div>
                <Button
                  aria-label={`Run case: ${label}`}
                  pending={pending}
                  onClick={() => (entry.caseId === id ? run({ case: id }) : openCase(id))}
                >
                  Run case
                </Button>
              </li>
            ))}
          </ul>
        </section>
      )}
      {cases.isError && (
        <p className="text-sm text-text-muted">
          Historical cases could not load. You can still enter a comparison.
        </p>
      )}

      <div role="status" className={pending ? "text-sm text-text-muted" : "sr-only"}>
        {pending && "Comparing the two windows…"}
        {comparison.state === "ready" && `Comparison ready. ${comparison.result.reasons[0]}`}
      </div>
      {comparison.state === "failed" && (
        <p
          ref={error}
          tabIndex={-1}
          role="alert"
          className="min-w-0 rounded-lg border border-danger bg-surface p-3 text-danger [overflow-wrap:anywhere]"
        >
          {comparison.message}
        </p>
      )}

      <details
        open={editorOpen}
        onToggle={(event) => setEditorOpen(event.currentTarget.open)}
        className="min-w-0 rounded-lg border border-border bg-surface"
      >
        <summary className="rounded-lg px-4 py-3 text-sm font-semibold">
          {comparison.state === "ready" ? "Edit comparison" : "Comparison inputs"}
        </summary>
        <div className="border-t border-border px-4 py-4">
          {lookup && (
            <p role="status" className="mb-4 text-sm text-text-muted">
              {mergeNotice(number ?? "", merge)}
              {merge.data &&
                entry.draft.changeAt &&
                Date.parse(entry.draft.changeAt) !== Date.parse(merge.data.mergedAt) &&
                ` The link gave the change time ${entry.draft.changeAt}. The page uses the recorded merge time, ${merge.data.mergedAt}.`}
            </p>
          )}
          <EffectEditor
            key={editor.revision}
            draft={editor.draft}
            workflows={merge.data?.workflows.map(({ path }) => path) ?? []}
            pending={pending}
            compare={run}
          />
        </div>
      </details>

      {comparison.state === "ready" && (
        <>
          {caseNote && <p className="text-sm text-text-muted">Case note: {caseNote}</p>}
          {(comparison.result.containment?.unchecked ?? 0) > 0 && (
            <p role="status" className="text-sm text-text-muted">
              {comparison.rechecks < maxRechecks
                ? `Checking ${comparison.result.containment?.unchecked} attempts against GitHub. The result updates when the check finishes.`
                : `${comparison.result.containment?.unchecked} attempts are still not checked against GitHub. Run the comparison again later.`}
            </p>
          )}
          <EffectResult result={comparison.result} heading={heading} />
        </>
      )}
    </main>
  );
}

function ChangeEffectView({ queryParameters, setQueryParameters }: SurfaceProps) {
  const entry = readEffectRoute(queryParameters);
  return (
    <Workspace
      key={JSON.stringify(entry)}
      entry={entry}
      openCase={(id) => setQueryParameters(new URLSearchParams({ case: id }))}
    />
  );
}

const surface = {
  path: "/change-effect",
  label: "Change effect",
  order: 50,
  queryParameters: effectMarkerParameters,
  Component: ChangeEffectView,
} satisfies SurfaceDescriptor;

export default surface;
