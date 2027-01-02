import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { whoAmIQuery } from "../../api/queries";
import {
  planSizeWords,
  type WaitingPlan,
  waitingPlansKey,
  waitingPlansQuery,
} from "../../api/waiting-plans";
import { Timestamp } from "../../components/list/age";
import { useIsHuman } from "../../hooks/useIsHuman";
import { compareTimestamps } from "../../lib/timestamps";
import { commandBarWaitBorder, textPrimaryOnSurface } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { planTitle } from "../going/plan-card/plan-rows";
import { loadRunView, useRunView } from "../going/plan-card/run-view-store";
import { restingModel, usePlanGate } from "../going/plan-card/usePlanBar";
import { useRun, useRunRead } from "../going/plan-card/useRun";

export const WAITING_PLANS_NOT_LOADED = "Couldn't load the command bar's plans that wait for you.";

export const PLAN_GONE = "Dispatch no longer has this plan.";

function OpenedPlan({
  plan,
  toBox,
}: {
  readonly plan: WaitingPlan;
  readonly toBox: () => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const login = useQuery(whoAmIQuery()).data?.login;
  const live = useRun(plan.run, login);
  const viewRef = useRef<HTMLDivElement>(null);
  const runView = useRunView();
  const waits = live.plan?.state === "waiting";
  const gate = usePlanGate(live, plan.run, viewRef, true);
  useEffect(() => {
    if (!waits) void queryClient.invalidateQueries({ queryKey: waitingPlansKey });
  }, [queryClient, waits]);
  if (live.gone) return <p className={`mt-2 text-sm ${dangerText}`}>{PLAN_GONE}</p>;
  if (runView === undefined) return null;
  return (
    <div className="-mx-3 mt-2">
      <runView.RunView
        model={{
          ...restingModel(live, login, toBox, []),
          enter: gate.enter,
          enterApproves: gate.onPlan?.act === "approve",
        }}
        viewRef={viewRef}
      />
    </div>
  );
}

function WaitingPlanItem({
  open,
  plan,
  waiting,
  onToggle,
}: {
  readonly open: boolean;
  readonly plan: WaitingPlan;
  readonly waiting: boolean;
  readonly onToggle: () => void;
}): ReactNode {
  const opener = useRef<HTMLButtonElement>(null);
  const rows = useRunRead(plan.run).run?.plan?.rows ?? [];
  const named = rows.length === 0 ? planSizeWords(plan) : planTitle(rows);
  const said = ["Plan", named, ...(waiting ? [] : ["answered"]), `from ${plan.title}`];
  if (plan.run !== "") return null;
  return (
    <article
      aria-label={said.join(" · ")}
      className={`rounded-lg border-l-4 px-4 pt-3 pb-3 shadow-sm ${card} ${commandBarWaitBorder}`}
      data-waiting-plan={plan.run}
    >
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2">
        <h3 className={`min-w-0 flex-1 text-sm break-words ${textPrimaryOnSurface}`}>
          <span className="font-semibold">Plan</span> · {named}
          {waiting ? null : " · answered"}
          <span className={textMutedOnSurface}>
            {` · from ${plan.title} · `}
            <Timestamp at={plan.at} />
          </span>
        </h3>
        <Button
          aria-expanded={open}
          onClick={onToggle}
          ref={opener}
          variant={open ? "secondary" : "primary"}
        >
          {open ? "Close the plan" : "Review"}
        </Button>
      </div>
      {open ? <OpenedPlan plan={plan} toBox={() => opener.current?.focus()} /> : null}
    </article>
  );
}

function newestFirst(a: WaitingPlan, b: WaitingPlan): number {
  const at = compareTimestamps(b.at, a.at);
  if (at !== 0) return at;
  return a.run < b.run ? 1 : a.run > b.run ? -1 : 0;
}

export function InboxPlansSection(): ReactNode {
  const plans = useQuery({ ...waitingPlansQuery(), enabled: useIsHuman() });
  const [opened, setOpened] = useState<ReadonlyMap<string, WaitingPlan>>(() => new Map());
  const listed = plans.data ?? [];
  const answeredHere = [...opened.values()].filter(
    (plan) => !listed.some((waiting) => waiting.run === plan.run)
  );
  const shown = [...listed, ...answeredHere].sort(newestFirst);
  const anyShown = shown.length > 0;
  useEffect(() => {
    if (anyShown) void loadRunView().catch(() => undefined);
  }, [anyShown]);
  if (plans.isError && shown.length === 0) {
    return <p className={dangerText}>{WAITING_PLANS_NOT_LOADED}</p>;
  }
  if (shown.length === 0) return null;
  const toggle = (plan: WaitingPlan) =>
    setOpened((current) => {
      const next = new Map(current);
      if (next.has(plan.run)) next.delete(plan.run);
      else next.set(plan.run, plan);
      return next;
    });
  return (
    <section aria-label="Plans that wait for you" className="mb-6">
      <ul className="space-y-3">
        {shown.map((plan) => (
          <li key={plan.run}>
            <WaitingPlanItem
              onToggle={() => toggle(plan)}
              open={opened.has(plan.run)}
              plan={plan}
              waiting={listed.some((waiting) => waiting.run === plan.run)}
            />
          </li>
        ))}
      </ul>
    </section>
  );
}
