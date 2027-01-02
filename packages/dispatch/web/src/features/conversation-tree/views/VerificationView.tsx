import { PaletteScope } from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { StatementState } from "../../../lib/check-state";
import { shortCommit } from "../../../lib/commits";
import type { TreeRow } from "../assemble";
import { checkFields } from "../check-fields";
import { rowIdOf } from "../row-id";
import { type CheckReading, verificationEntries } from "./tree-views";
import { CheckMark, CheckResults, FilterPress, StatementMark } from "./VerificationParts";
import { useVerificationHands } from "./verification-hands";
import { Empty, Item, NothingYet, PAIR, PAIR_SECOND, useView, WaitMark, Words } from "./view-parts";
import { VIEW_WORDS } from "./view-words";

const USUAL_WHEN = "before_merge";

const HOW = ["surface", "run"] as const;

const STATES: readonly StatementState[] = ["met", "not_met", "unknown"];

const NO_BLOCKS = [] as const;

type Only = StatementState | "all";

function ServesAbove({
  row,
  beside,
}: {
  readonly row: TreeRow;
  readonly beside: string | undefined;
}): ReactNode {
  const { tree } = useView();
  const above = (row.node.serves ?? []).filter(
    (address) => address !== beside && !tree.byAddress.has(address)
  );
  if (above.length === 0) return null;
  return (
    <div className="mt-1 text-xs text-page-muted" data-view-serves-above="">
      {VIEW_WORDS.serves} <span className="[overflow-wrap:anywhere]">{above.join(", ")}</span>
    </div>
  );
}

function Check({
  id,
  named,
  reading,
  beside,
}: {
  readonly id: string;
  readonly named: string | undefined;
  readonly reading: CheckReading | undefined;
  readonly beside?: string;
}): ReactNode {
  const { tree } = useView();
  const row = tree.rows.get(id);
  if (row === undefined) return null;
  const fields = checkFields(row.node.attributes);
  const fails = fields.find((field) => field.name === "negative_control");
  const when =
    row.node.attributes.when?.trim() === USUAL_WHEN
      ? undefined
      : fields.find((field) => field.name === "when");
  const parts: ReactNode[] = [];
  if (reading !== undefined) parts.push(<CheckMark key="state" state={reading.state} />);
  if (when !== undefined) {
    if (parts.length > 0) parts.push(<span key="dot runs">·</span>);
    parts.push(
      <span className="text-page-muted" data-view-runs="" key="runs">
        {VIEW_WORDS.runs(when.value)}
      </span>
    );
  }
  if (row.state === "proposed") {
    if (parts.length > 0) parts.push(<span key="dot waits">·</span>);
    parts.push(<WaitMark key="waits" row={row} />);
  }
  return (
    <Item data-view-check={id} row={row}>
      <Words row={row} tone="text-page-ink" />
      <div className="mt-1 text-xs text-page-muted" data-view-fails="">
        <span className="font-semibold text-page-quiet">{VIEW_WORDS.failsWhen}</span>{" "}
        {fails === undefined ? (
          <span className="text-page-failed" data-view-no-fails="">
            {VIEW_WORDS.noFailsWhen}
          </span>
        ) : (
          <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{fails.value}</span>
        )}
      </div>
      {fields
        .filter((field) => (HOW as readonly string[]).includes(field.name))
        .map((field) => (
          <div
            className="mt-1 text-xs text-page-muted"
            data-view-field={field.name}
            key={field.name}
          >
            <span className="font-semibold text-page-quiet">{field.label}</span>{" "}
            <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{field.value}</span>
          </div>
        ))}
      {parts.length === 0 ? null : (
        <div className="mt-1 flex flex-wrap items-center gap-x-1 text-xs">{parts}</div>
      )}
      <ServesAbove beside={beside} row={row} />
      {reading === undefined ? null : <CheckResults named={named} reading={reading} />}
    </Item>
  );
}

interface Landing {
  readonly row: string | undefined;
  readonly at: RefObject<HTMLDivElement | null>;
}

function useLanding(only: Only, setOnly: (only: Only) => void): Landing {
  const { target } = useVerificationHands();
  const at = useRef<HTMLDivElement>(null);
  const landed = useRef<string | undefined>(undefined);
  const [reset, setReset] = useState<string>();
  if (target !== undefined && reset !== target.key) {
    setReset(target.key);
    if (only !== "all") setOnly("all");
  }
  useLayoutEffect(() => {
    const found = at.current;
    if (target === undefined || landed.current === target.key) return;
    if (found === null || found.closest("[hidden]") !== null) return;
    landed.current = target.key;
    found.querySelector<HTMLElement>("[data-view-open]")?.focus({ preventScroll: true });
    found.scrollIntoView({ block: "start" });
  });
  return { at, row: target === undefined ? undefined : rowIdOf("requirement", target.statement) };
}

export function VerificationView(): ReactNode {
  const { tree } = useView();
  const { checks: blocks, childChecks, unread } = useVerificationHands();
  const reading = useMemo(
    () => verificationEntries(tree, blocks ?? NO_BLOCKS, childChecks),
    [tree, blocks, childChecks]
  );
  const [only, setOnly] = useState<Only>("all");
  const landing = useLanding(only, setOnly);
  const told = unread !== true;
  if (
    reading.statements.length === 0 &&
    reading.elsewhere.length === 0 &&
    reading.loose.length === 0
  ) {
    return <Empty words={VIEW_WORDS.noRequirements} />;
  }
  const counts = new Map<Only, number>([["all", reading.statements.length]]);
  for (const state of STATES) {
    counts.set(
      state,
      reading.statements.filter((entry) => !entry.pending && entry.state === state).length
    );
  }
  const checked = reading.statements.filter((entry) => entry.checks.length > 0).length;
  const shown = reading.statements.filter(
    (entry) => only === "all" || (!entry.pending && entry.state === only)
  );
  return (
    <>
      {told ? (
        <PaletteScope name="page">
          <div
            className="flex flex-wrap items-center gap-x-3 gap-y-1 pb-2 text-xs"
            data-view-head=""
          >
            <span className="text-page-muted" data-view-covered="">
              {VIEW_WORDS.covered(checked, reading.statements.length)}
            </span>
            {reading.commit === undefined ? null : (
              <span className="text-page-quiet" data-view-commit={reading.commit}>
                {VIEW_WORDS.resultsAt(shortCommit(reading.commit))}
              </span>
            )}
            <fieldset aria-label={VIEW_WORDS.byState} className="flex flex-wrap gap-x-3">
              {(["all", ...STATES] as const).map((state) => (
                <FilterPress
                  chosen={only === state}
                  key={state}
                  onPress={() => setOnly(state)}
                  state={state}
                  words={`${state === "all" ? VIEW_WORDS.all : VIEW_WORDS.statementStates[state]} ${counts.get(state) ?? 0}`}
                />
              ))}
            </fieldset>
          </div>
        </PaletteScope>
      ) : null}
      {shown.length === 0 && only !== "all" ? (
        <Empty words={VIEW_WORDS.noneReads(VIEW_WORDS.statementStates[only])} />
      ) : null}
      {shown.map((entry) => {
        const row = tree.rows.get(entry.requirement);
        if (row === undefined) return null;
        return (
          <div
            className={PAIR}
            data-view-requirement={row.id}
            data-view-statement-state={told && !entry.pending ? entry.state : ""}
            key={row.id}
            ref={row.id === landing.row ? landing.at : undefined}
          >
            <Item row={row}>
              <Words row={row} tone="text-page-muted" />
              <div className="mt-1 flex flex-wrap items-center gap-x-1 text-xs">
                {told && !entry.pending ? (
                  <StatementMark checked={entry.checks.length > 0} state={entry.state} />
                ) : null}
                {told && !entry.pending && row.state === "proposed" ? <span>·</span> : null}
                <WaitMark row={row} />
              </div>
            </Item>
            <div className={PAIR_SECOND}>
              {entry.checks.length === 0 ? (
                <NothingYet data-view-no-check="" of="check" words={VIEW_WORDS.noCheck} />
              ) : (
                entry.checks.map((check) => (
                  <Check
                    id={check}
                    key={check}
                    named={reading.commit}
                    reading={told ? reading.checks.get(check) : undefined}
                  />
                ))
              )}
            </div>
          </div>
        );
      })}
      {only !== "all"
        ? null
        : reading.elsewhere.map((entry) => (
            <div className={PAIR} data-view-elsewhere={entry.address} key={entry.address}>
              <div
                className="min-w-0 pl-6 text-sm leading-prose [overflow-wrap:anywhere] text-page-muted"
                data-view-elsewhere-statement=""
              >
                {entry.address}
              </div>
              <div className={PAIR_SECOND}>
                {entry.checks.map((check) => (
                  <Check
                    beside={entry.address}
                    id={check}
                    key={check}
                    named={reading.commit}
                    reading={told ? reading.checks.get(check) : undefined}
                  />
                ))}
              </div>
            </div>
          ))}
      {only !== "all" || reading.loose.length === 0 ? null : (
        <div className={PAIR} data-view-loose="">
          <p className="pl-6 text-sm leading-prose text-page-quiet">{VIEW_WORDS.loose}</p>
          <div className={PAIR_SECOND}>
            {reading.loose.map((check) => (
              <Check
                id={check}
                key={check}
                named={reading.commit}
                reading={told ? reading.checks.get(check) : undefined}
              />
            ))}
          </div>
        </div>
      )}
    </>
  );
}
