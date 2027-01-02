import type { CheckResult } from "@legion/contracts";
import { PaletteScope, TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode, useState } from "react";
import { checkHistoryQuery } from "../../../api/queries";
import { Timestamp } from "../../../components/list/age";
import { type CheckState, newestFirst, type StatementState } from "../../../lib/check-state";
import { STATE_GLYPH_PATHS } from "../../../lib/check-state-glyphs";
import { shortCommit } from "../../../lib/commits";
import { AgentName } from "../../refs/AgentName";
import { FramedReference } from "../../refs/DispatchPicture";
import type { TreeRow } from "../assemble";
import { type CheckReading, servingChecks, statementReadingOf } from "./tree-views";
import { useVerificationHands } from "./verification-hands";
import { INLINE_LINK, PressLink, useView, WaitMark } from "./view-parts";
import { VIEW_WORDS } from "./view-words";

type DataPart = Readonly<Record<`data-view-${string}`, string>>;

const STATEMENT_TONE: Readonly<Record<StatementState, string>> = {
  met: "text-page-passed",
  not_met: "text-page-failed",
  unknown: "text-page-quiet",
};

function checkTone(state: CheckState): string {
  if (state === "passed") return "text-page-passed";
  return state === "failed" ? "text-page-failed" : "text-page-quiet";
}

function StateMark({
  glyph,
  tone,
  words,
  ...part
}: {
  readonly glyph: string;
  readonly tone: string;
  readonly words: string;
} & DataPart): ReactNode {
  return (
    <span className={`inline-flex items-baseline gap-1 ${tone}`} {...part}>
      <svg
        aria-hidden
        className="size-3 shrink-0 self-center"
        data-glyph={glyph}
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        viewBox="0 0 16 16"
      >
        <path d={STATE_GLYPH_PATHS[glyph] ?? "M2 8 h12"} />
      </svg>
      {words}
    </span>
  );
}

export function StatementMark({
  state,
  checked,
}: {
  readonly state: StatementState;
  readonly checked: boolean;
}): ReactNode {
  return (
    <StateMark
      data-view-state={state}
      glyph={checked ? `statement-${state.replace("_", "-")}` : "statement-no-check"}
      tone={STATEMENT_TONE[state]}
      words={VIEW_WORDS.statementStates[state]}
    />
  );
}

export function CheckMark({ state }: { readonly state: CheckState }): ReactNode {
  return (
    <StateMark
      data-view-check-state={state}
      glyph={`check-${state}`}
      tone={checkTone(state)}
      words={VIEW_WORDS.checkStates[state]}
    />
  );
}

function ResultLine({
  result,
  earlier,
  named,
}: {
  readonly result: CheckResult;
  readonly earlier: boolean;
  readonly named?: string | undefined;
}): ReactNode {
  const head: ReactNode[] = [];
  const add = (key: string, part: ReactNode): void => {
    head.push(
      <Fragment key={key}>
        {head.length === 0 ? null : " · "}
        {part}
      </Fragment>
    );
  };
  if (earlier) {
    add(
      "verdict",
      <span className={result.verdict === "pass" ? "text-page-passed" : "text-page-failed"}>
        {VIEW_WORDS.verdicts[result.verdict] ?? result.verdict}
      </span>
    );
  }
  if (result.commit_sha !== "" && (earlier || result.commit_sha !== named)) {
    add("commit", <code className="font-mono">{shortCommit(result.commit_sha)}</code>);
  }
  if (result.retracted !== undefined) add("retracted", VIEW_WORDS.retracted);
  if (earlier) {
    add(
      "told",
      <span data-view-result-told="">
        <AgentName actor={result.actor} inline />
        {" · "}
        <Timestamp at={result.created_at} />
      </span>
    );
  }
  return (
    <div className="mt-1 text-xs text-page-muted" data-view-result={result.id}>
      {head}
      {result.observed.trim() === "" ? null : (
        <div
          className={`${head.length === 0 ? "" : "mt-1 "}whitespace-pre-wrap [overflow-wrap:anywhere]`}
        >
          {result.observed}
        </div>
      )}
      {(result.screenshots ?? []).map((reference) => (
        <span className="mt-1 block" data-view-screenshot="" key={reference}>
          <FramedReference reference={reference} />
        </span>
      ))}
    </div>
  );
}

function Press({
  children,
  onPress,
  ...aria
}: {
  readonly children: string;
  readonly onPress: () => void;
  readonly "aria-expanded"?: boolean;
  readonly "aria-pressed"?: boolean;
} & DataPart): ReactNode {
  return (
    <span className="inline-flex">
      <TextButton onClick={onPress} tone="inherit" wrap {...aria}>
        <span className={INLINE_LINK}>{children}</span>
      </TextButton>
    </span>
  );
}

export function CheckResults({
  reading,
  named,
}: {
  readonly reading: CheckReading;
  readonly named: string | undefined;
}): ReactNode {
  const { issueKey } = useView();
  const [open, setOpen] = useState(false);
  const block = reading.block;
  const history = useQuery({
    ...checkHistoryQuery(issueKey, block?.block_id ?? ""),
    enabled: open && block !== undefined && reading.count > reading.results.length,
  });
  const latest = reading.shown;
  if (latest === undefined) return null;
  const read = history.data?.checks?.find((check) => check.block_id === block?.block_id);
  const results = open && read !== undefined ? newestFirst(read.results ?? []) : reading.results;
  const before = results.filter((result) => result.id !== latest.id);
  const earlier = reading.count - 1;
  const waiting = open && reading.count > reading.results.length && read === undefined;
  return (
    <div data-view-results="">
      <ResultLine earlier={false} named={named} result={latest} />
      {earlier <= 0 ? null : (
        <PaletteScope name="page">
          <div className="mt-1 text-xs text-page-quiet">
            <Press aria-expanded={open} data-view-earlier="" onPress={() => setOpen(!open)}>
              {open ? VIEW_WORDS.hideEarlier : VIEW_WORDS.earlier(earlier)}
            </Press>
          </div>
        </PaletteScope>
      )}
      {!open ? null : waiting ? (
        <div className="mt-1 text-xs text-page-quiet" data-view-earlier-waits="">
          {history.isError ? VIEW_WORDS.earlierFailed : VIEW_WORDS.earlierLoading}
        </div>
      ) : (
        before.map((result) => <ResultLine earlier key={result.id} result={result} />)
      )}
    </div>
  );
}

export function FilterPress({
  chosen,
  onPress,
  words,
  state,
}: {
  readonly chosen: boolean;
  readonly onPress: () => void;
  readonly words: string;
  readonly state: string;
}): ReactNode {
  return (
    <span className={`inline-flex ${chosen ? "text-page-ink" : "text-page-quiet"}`}>
      <TextButton
        aria-pressed={chosen}
        data-view-filter={state}
        onClick={onPress}
        tone="inherit"
        wrap
      >
        <span className={chosen ? "underline decoration-page-hair" : ""}>{words}</span>
      </TextButton>
    </span>
  );
}

export function CheckCount({ row }: { readonly row: TreeRow }): ReactNode {
  const { tree } = useView();
  const { checks, loading, verifyHrefOf, onVerify } = useVerificationHands();
  const count = (servingChecks(tree).get(row.id) ?? []).length;
  const reading = checks === undefined ? undefined : statementReadingOf(tree, checks, row.id);
  const words = VIEW_WORDS.checkCount(count);
  return (
    <div className="mt-1 text-xs text-page-quiet" data-view-check-count={String(count)}>
      {verifyHrefOf === undefined || onVerify === undefined ? (
        <span>{words}</span>
      ) : (
        <PressLink
          className={INLINE_LINK}
          data-view-verify={row.id}
          href={verifyHrefOf(row.node.id)}
          onPress={() => onVerify(row.node.id)}
        >
          {words}
        </PressLink>
      )}
      {reading === undefined ? null : (
        <>
          {" · "}
          <StatementMark checked={count > 0} state={reading.state} />
        </>
      )}
      {row.state === "proposed" && loading !== true ? (
        <>
          {" · "}
          <WaitMark row={row} />
        </>
      ) : null}
    </div>
  );
}
