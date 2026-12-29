import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";

import { Timestamp } from "../../components/list/age";
import { useIsHuman } from "../../hooks/useIsHuman";
import { compareTimestamps } from "../../lib/timestamps";
import { commandBarWaitBorder, textPrimaryOnSurface } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { RunView } from "../going/plan-card/PlanCard";
import { useInboxPlanRun } from "./useInboxPlanRun";
import {
  conversationPlaceWords,
  planSizeWords,
  type WaitingPlan,
  waitingPlansQuery,
} from "./waiting-plans";

export const WAITING_PLANS_NOT_LOADED = "Couldn't load the command bar's plans that wait for you.";

function OpenedPlan({
  plan,
  toBox,
}: {
  readonly plan: WaitingPlan;
  readonly toBox: () => void;
}): ReactNode {
  const model = useInboxPlanRun(plan, toBox);
  const viewRef = useRef<HTMLDivElement>(null);
  return (
    <div className="-mx-3 mt-2">
      <RunView model={model} viewRef={viewRef} />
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
  const titleId = `waiting-plan-${plan.run}`;
  return (
    <article
      aria-labelledby={titleId}
      className={`rounded-xl border-l-4 px-4 pt-3 pb-3 shadow-sm ${card} ${commandBarWaitBorder}`}
      data-waiting-plan={plan.run}
    >
      <p className={`text-xs font-semibold tracking-wide uppercase ${textMutedOnSurface}`}>
        {waiting ? "Command bar · waits for you" : "Command bar · answered"}
      </p>
      <h3 className={`mt-1 text-sm break-words ${textPrimaryOnSurface}`} id={titleId}>
        {waiting ? `The command bar waits for your approval: ${plan.title}` : plan.title}
      </h3>
      <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
        {planSizeWords(plan)}, {conversationPlaceWords(plan.context)} · <Timestamp at={plan.at} />
      </p>
      <div className="mt-2">
        <Button
          aria-expanded={open}
          onClick={onToggle}
          ref={opener}
          variant={open ? "secondary" : "primary"}
        >
          {open ? "Close the plan" : "Open the plan"}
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
