import type { PlanFacts, PlanRecord } from "@legion/contracts/dispatch-api-v2";
import { durationText } from "@legion/contracts/elapsed-text";
import { LEGION_PLAN_RATING_MOST } from "@legion/contracts/legion-roles";
import { Count } from "@legion/design/ui";
import type { ColumnDef } from "@tanstack/react-table";
import { createContext, type ReactNode, useContext, useState } from "react";
import { Link } from "react-router-dom";

import type { FactsByKey } from "../../api/done-issues";
import { PanelTrigger } from "../../components/PanelTrigger";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { ProgressChips } from "../issue/ProgressChips";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import { AgentName, useAgentText } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { createdBy, type Item } from "./issues-table-model";

export const PlanFactsContext = createContext<FactsByKey>({});

const MINUTE_MS = 60_000;
const FACT = `text-xs ${textSecondaryOnCanvas}`;
const NUMBER = `block text-right whitespace-nowrap tabular-nums ${FACT}`;
const NO_FACT = <span className={`block ${FACT}`}>—</span>;

const plural = (count: number, one: string) => `${count} ${one}${count === 1 ? "" : "s"}`;

function WholeOnPress({
  children,
  label,
  strong,
  words,
}: {
  children: ReactNode;
  label: string;
  strong?: string;
  words: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <span className="flex min-w-0">
      <PanelTrigger
        appearance={{
          className: `min-w-0 cursor-pointer text-left any-pointer-coarse:-my-3 any-pointer-coarse:min-h-11 ${FACT} ${linkHoverText}`,
          kind: "class",
        }}
        label={
          <span className="block min-w-0 truncate underline decoration-dotted underline-offset-2">
            {strong === undefined ? null : (
              <strong className={textPrimaryOnCanvas}>{strong} </strong>
            )}
            {words}
          </span>
        }
        onOpenChange={setOpen}
        open={open}
        panelClassName="flex max-h-[min(30rem,var(--available-height))] w-[min(22rem,var(--available-width))] flex-col gap-3 overflow-auto break-words p-3 text-sm"
        title={label}
      >
        {() => children}
      </PanelTrigger>
    </span>
  );
}

const planName = ({ source }: PlanRecord) => (source === "owner" ? "Owner" : "Default");

function PlanCell({ issue, plans }: { issue: string; plans: readonly PlanRecord[] }): ReactNode {
  const [newest] = plans;
  if (newest === undefined) return NO_FACT;
  const runs = new Set(plans.map(({ generation }) => generation)).size;
  const words = [
    planName(newest),
    plural((newest.tasks ?? []).length, "task"),
    ...(runs === 1 ? [] : [plural(runs, "run")]),
  ];
  return (
    <WholeOnPress label={`The plan of ${issue}`} words={words.join(", ")}>
      {plans.map((plan, index) => (
        <section key={`${plan.id}:${plan.version ?? `selection-${index}`}`}>
          <h3 className={`font-semibold ${textPrimaryOnCanvas}`}>
            {`${planName(plan)} plan · run ${plan.generation}`}
            {plan.version === null ? null : ` · version ${plan.version}`}
          </h3>
          <ol className={`mt-1 list-decimal space-y-1 pl-6 ${textSecondaryOnCanvas}`}>
            {(plan.tasks ?? []).map((task) => (
              <li key={task.id}>
                <span className={textPrimaryOnCanvas}>{task.id}</span>
                {task.steps?.length ? `: ${task.steps.join(", ")}` : null}
              </li>
            ))}
          </ol>
        </section>
      ))}
    </WholeOnPress>
  );
}

const score = (rating: number) => `${rating}/${LEGION_PLAN_RATING_MOST}`;

function RatingCell({
  issue,
  ratings,
}: {
  issue: string;
  ratings: NonNullable<PlanFacts["ratings"]>;
}): ReactNode {
  const [first] = ratings;
  if (first === undefined) return NO_FACT;
  return (
    <WholeOnPress
      label={`The rating of ${issue}`}
      strong={ratings.map(({ rating }) => score(rating)).join(", ")}
      words={first.reason}
    >
      {ratings.map(({ rating, reason, step_id: step }) => (
        <p className={textSecondaryOnCanvas} key={step}>
          <strong className={textPrimaryOnCanvas}>{score(rating)}</strong> {reason}
        </p>
      ))}
    </WholeOnPress>
  );
}

function planDuration({
  ended_at: ended,
  started_at: started,
}: Pick<PlanFacts, "ended_at" | "started_at">): string {
  if (started === null || ended === null) return "n/a";
  const elapsed = Date.parse(ended) - Date.parse(started);
  return elapsed < 0 ? "n/a" : durationText(elapsed / MINUTE_MS);
}

function FactCell({
  children,
  issue,
}: {
  children: (facts: PlanFacts) => ReactNode;
  issue: string;
}): ReactNode {
  const facts = useContext(PlanFactsContext)[issue];
  return facts === undefined ? null : children(facts);
}

const factColumn = <Id extends string>(
  id: Id,
  header: string,
  size: number,
  draw: (facts: PlanFacts, issue: string) => ReactNode
) => ({
  id,
  min: size,
  size,
  rendering: (): Partial<ColumnDef<Item>> => ({
    cell: ({ row }) => {
      const { key } = row.original.issue;
      return <FactCell issue={key}>{(facts) => draw(facts, key)}</FactCell>;
    },
    header,
  }),
});

const numberColumn = <Id extends string>(
  id: Id,
  header: string,
  size: number,
  text: (facts: PlanFacts) => number | string
) => {
  const column = factColumn(id, header, size, (facts) => (
    <span className={NUMBER}>{text(facts)}</span>
  ));
  return { ...column, rendering: () => ({ ...column.rendering(), meta: { numeric: true } }) };
};

export const FACT_COLUMNS = [
  factColumn("plan", "Plan", 110, ({ plans }, issue) => (
    <PlanCell issue={issue} plans={plans ?? []} />
  )),
  numberColumn("duration", "Duration", 68, planDuration),
  numberColumn("attempts", "Attempts", 70, ({ attempts }) => attempts),
  numberColumn("failures", "Failures", 64, ({ failures }) => failures),
  numberColumn("fixes", "Fixes", 48, ({ fixes }) => fixes),
  factColumn("retro", "Rating", 104, ({ ratings }, issue) => (
    <RatingCell issue={issue} ratings={ratings ?? []} />
  )),
] as const;

export type FactColumnId = (typeof FACT_COLUMNS)[number]["id"];

export function TwoLineTitle({ issue }: { issue: Item["issue"] }): ReactNode {
  const more =
    issue.open_asks > 0 ||
    issue.parent !== null ||
    issue.route_status === "no_holder" ||
    issue.progress.children !== null ||
    issue.progress.tasks !== null;
  return (
    <div className="line-clamp-2 max-h-10 min-w-0 break-words" title={issue.title}>
      {more ? (
        <>
          <span aria-hidden className="float-right h-5 w-0" />
          <span className="clear-both float-right flex h-5 max-w-full items-center justify-end gap-1 pl-2">
            <span className="flex h-5 min-w-0 flex-wrap items-center gap-x-1 overflow-hidden before:h-5 before:content-[''] *:h-5 *:py-0 empty:hidden">
              {issue.open_asks > 0 ? <Count attention value={issue.open_asks} /> : null}
              <ProgressChips progress={issue.progress} />
            </span>
            <UnreachableRouteMarker issue={issue} />
            {issue.parent === null ? null : (
              <Link
                className={`ds-press min-h-0! min-w-0! shrink-0 whitespace-nowrap text-xs ${linkText} ${linkHoverText}`}
                title={`Part of ${issue.parent}`}
                to={buildIssuePath({ key: issue.parent, kind: "issue" })}
                {...referenceTriggerProps({ key: issue.parent, kind: "issue" })}
              >
                {issue.parent}
              </Link>
            )}
          </span>
        </>
      ) : null}
      <Link
        aria-label={`${issue.key} ${issue.title}`}
        className={`inline! ${textPrimaryOnCanvas} ${linkHoverText}`}
        data-issue-link
        to={buildIssuePath({ key: issue.key, kind: "issue" })}
        {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
      >
        {issue.title}
      </Link>
    </div>
  );
}

export function TwoLineAuthor({ issue }: { issue: Item["issue"] }): ReactNode {
  const actor = createdBy(issue);
  const text = useAgentText(actor);
  return actor === null ? (
    <span className={textSecondaryOnCanvas}>Unknown</span>
  ) : (
    <div className="line-clamp-2 min-w-0 [&_a]:inline!" title={text.label(actor)}>
      <AgentName actor={actor} />
    </div>
  );
}
