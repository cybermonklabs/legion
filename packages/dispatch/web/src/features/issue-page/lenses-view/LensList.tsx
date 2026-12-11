import { useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { ApiError } from "../../../api/client";
import { pageHeaderControl } from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import { useRowOnScreen } from "../NodeRow";
import { CHILDREN_INITIAL_WINDOW, type OutlineHost } from "../outline/outline-source";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, LENS_WORDS } from "../page-words";
import { FailedReadLine } from "../slots/failed-read-line";
import { LensControl, type LensControlProps } from "./LensControl";
import { LensAttribution, LensRow, type LensTextRenderer, renderLensText } from "./LensRow";
import { defaultLensApi, type LensApi, lensChainQuery, type NodeLenses } from "./lens-api";
import {
  drawsLenses,
  type LensChip,
  type LensNameLookup,
  type LensPlacement,
  type LensRowModel,
  type LensTarget,
  lensNodeId,
  projectLensChain,
  projectLensList,
} from "./lens-model";

export type LensActionsRenderer = (target: LensTarget, triggeredBy?: string) => ReactNode;

export interface LensListProps {
  readonly read: NodeLenses;
  readonly issueKey: string;
  readonly view: OutlineHost;
  /** True only when the host already draws this node; this component never admits its parent. */
  readonly nodeDrawn: boolean;
  readonly placement?: LensPlacement;
  readonly parentLevel?: number;
  readonly focusLensId?: string;
  readonly api?: LensApi;
  readonly name?: LensNameLookup;
  readonly renderText?: LensTextRenderer;
  readonly renderActions?: LensActionsRenderer;
  readonly reread?: LensControlProps["reread"];
  readonly onLanded?: LensControlProps["onLanded"];
}

/** Takes an already-read node, never reads or draws a parent the host did not select. */
export function LensList({
  api: lensApi = defaultLensApi,
  focusLensId,
  issueKey,
  name,
  nodeDrawn,
  onLanded,
  parentLevel = 1,
  placement = "row",
  read,
  renderActions,
  renderText = renderLensText,
  reread,
  view,
}: LensListProps): ReactNode {
  const [shown, setShown] = useState(CHILDREN_INITIAL_WINDOW);
  const model = projectLensList({ read, issueKey, view, placement, nodeDrawn, name });
  if (!drawsLenses(view, placement, nodeDrawn)) return null;
  const focusedAt = model.lenses.findIndex(
    (lens) => lens.id === focusLensId || lens.lens.address === focusLensId
  );
  const visible = Math.max(shown, focusedAt + 1);
  const controls = { api: lensApi, issueKey, onLanded, placement, reread, view };
  return (
    <div className="min-w-0" data-lens-list="" data-lens-placement={placement}>
      {model.lenses.slice(0, visible).map((model) => {
        const focus = model.id === focusLensId || model.lens.address === focusLensId;
        const actions = renderActions?.({ address: model.lens.address, kind: "lens" }) ?? (
          <LensControl {...controls} target={{ address: model.lens.address, kind: "lens" }} />
        );
        if (placement !== "row") {
          return (
            <SurfaceLens
              actions={actions}
              controls={controls}
              focus={focus}
              key={model.id}
              model={model}
              placement={placement}
              renderText={renderText}
            />
          );
        }
        const details = <LensTriggers model={model} />;
        const children = (
          <>
            {model.findings.map(({ finding, id }) => (
              <LensRow
                actions={
                  renderActions?.(
                    { address: finding.address, kind: "lens_block" },
                    model.lens.address
                  ) ?? (
                    <LensControl
                      {...controls}
                      target={{ address: finding.address, kind: "lens_block" }}
                      triggeredBy={model.lens.address}
                    />
                  )
                }
                address={finding.address}
                id={id}
                key={id}
                kind="lens_block"
                level={parentLevel + 2}
                state={finding.state}
                visibility={finding.visibility}
                words={renderText(finding.text, finding.text_tree)}
              />
            ))}
            {model.risks.map(({ risk, id, checks }) => (
              <LensRow
                actions={
                  renderActions?.({ address: risk.address, kind: "risk" }) ?? (
                    <LensControl {...controls} target={{ address: risk.address, kind: "risk" }} />
                  )
                }
                address={risk.address}
                context={<RiskDetails checks={checks} risk={risk} renderText={renderText} />}
                id={id}
                key={id}
                kind="risk"
                level={parentLevel + 2}
                state={risk.state}
                visibility={risk.visibility}
                words={renderText(risk.heading, risk.heading_tree)}
              />
            ))}
          </>
        );
        return (
          <Fragment key={model.id}>
            <LensRow
              actions={actions}
              address={model.lens.address}
              attribution={<LensAttribution author={model.author} time={model.time} />}
              context={details}
              focus={focus}
              id={model.id}
              kind="lens"
              level={parentLevel + 1}
              state={model.lens.state}
              visibility={model.lens.visibility}
              words={<LensWords model={model} renderText={renderText} />}
            />
            {children}
          </Fragment>
        );
      })}
      {visible >= model.lenses.length ? null : (
        <button
          className={pageHeaderControl}
          onClick={() => setShown(visible + CHILDREN_INITIAL_WINDOW)}
          type="button"
          {...pageChrome}
        >
          {`${LENS_WORDS.next} · ${model.lenses.length - visible} ${LENS_WORDS.left}`}
        </button>
      )}
      {model.chains.map((chain) => (
        <ChainDisclosure
          api={lensApi}
          issueKey={issueKey}
          key={chain.seed}
          name={name}
          renderText={renderText}
          seed={chain.seed}
          stoppedAt={chain.stoppedAt}
        />
      ))}
    </div>
  );
}

function LensWords({
  model,
  renderText,
}: {
  readonly model: LensRowModel;
  readonly renderText: LensTextRenderer;
}): ReactNode {
  return (
    <>
      <p className="m-0 whitespace-normal [overflow-wrap:anywhere]" data-lens-kind-words="">
        {model.kindWords}
      </p>
      {model.verdict === LENS_WORDS.noVerdict ? (
        <p className={`m-0 ${pageMutedText}`} {...pageChrome}>
          {LENS_WORDS.noVerdict}
        </p>
      ) : (
        renderText(model.verdict, model.lens.verdict_tree)
      )}
    </>
  );
}

export function LensLinks({
  chips,
  onFollow,
}: {
  readonly chips: readonly LensChip[];
  readonly onFollow?: (address: string) => void;
}): ReactNode {
  return chips.map((chip, index) => (
    <Fragment key={chip.address}>
      {index === 0 ? null : ", "}
      {onFollow !== undefined ? (
        <button
          className="underline underline-offset-2"
          data-lens-trigger-address={chip.address}
          onClick={() => onFollow(chip.address)}
          type="button"
          {...authorText}
        >
          {chip.words}
        </button>
      ) : chip.catalogue === true || chip.href === undefined ? (
        <span {...authorText}>{chip.words}</span>
      ) : (
        <Link
          className="underline underline-offset-2"
          data-lens-trigger-address={chip.address}
          to={chip.href}
          {...authorText}
        >
          {chip.words}
        </Link>
      )}
    </Fragment>
  ));
}

function LensTriggers({
  model,
  onFollow,
}: {
  readonly model: LensRowModel;
  readonly onFollow?: (address: string) => void;
}): ReactNode {
  return (
    <div className={`text-xs ${pageMutedText}`}>
      {model.triggeredBy.length === 0 ? null : (
        <p className="m-0">
          <span {...pageChrome}>{LENS_WORDS.triggeredBy}: </span>
          <LensLinks chips={model.triggeredBy} onFollow={onFollow} />
        </p>
      )}
      {model.triggered.length === 0 ? null : (
        <p className="m-0">
          <span {...pageChrome}>{LENS_WORDS.triggered}: </span>
          <LensLinks chips={model.triggered} onFollow={onFollow} />
        </p>
      )}
    </div>
  );
}

function RiskDetails({
  checks,
  renderText,
  risk,
}: {
  readonly checks: readonly LensChip[];
  readonly renderText: LensTextRenderer;
  readonly risk: LensRowModel["risks"][number]["risk"];
}): ReactNode {
  return (
    <div className="min-w-0">
      <div>
        <span {...pageChrome}>{LENS_WORDS.earlyWarning}: </span>
        {renderText(risk.early_warning, risk.early_warning_tree)}
      </div>
      <div>
        <span {...pageChrome}>{LENS_WORDS.prevention}: </span>
        {renderText(risk.prevention, risk.prevention_tree)}
      </div>
      <p className="m-0">
        <span {...pageChrome}>
          {checks.length === 0 ? LENS_WORDS.preventedByNothing : `${LENS_WORDS.preventedBy}: `}
        </span>
        <LensLinks chips={checks} />
      </p>
    </div>
  );
}

/** Memo and selected-text comment lenses never acquire an outline-row identity. */
function SurfaceLens({
  actions,
  controls,
  focus,
  model,
  placement,
  renderText,
}: {
  readonly actions: ReactNode;
  readonly controls: Omit<LensControlProps, "target">;
  readonly focus: boolean;
  readonly model: LensRowModel;
  readonly placement: Exclude<LensPlacement, "row">;
  readonly renderText: LensTextRenderer;
}): ReactNode {
  const element = useRef<HTMLElement>(null);
  const [focused, setFocused] = useState(false);
  useRowOnScreen(element, focused);
  useLayoutEffect(() => {
    if (focus) element.current?.focus();
  }, [focus]);
  return (
    <article
      className="my-2 min-w-0 [overflow-wrap:anywhere]"
      data-lens-address={model.lens.address}
      data-margin-lens={placement === "margin" ? "" : undefined}
      data-memo-lens={placement === "memo" ? "" : undefined}
      data-node-id={model.id}
      onBlur={(event) => {
        const to = event.relatedTarget;
        if (!(to instanceof Node && event.currentTarget.contains(to))) setFocused(false);
      }}
      onFocus={() => setFocused(true)}
      ref={element}
      tabIndex={-1}
    >
      <LensWords model={model} renderText={renderText} />
      <div className={`flex flex-wrap gap-2 text-xs ${pageMutedText}`}>
        <LensAttribution author={model.author} time={model.time} />
      </div>
      <LensTriggers model={model} />
      {model.findings.map(({ finding, id }) => (
        <div data-node-id={id} key={id}>
          {renderText(finding.text, finding.text_tree)}
          <LensControl
            {...controls}
            target={{ address: finding.address, kind: "lens_block" }}
            triggeredBy={model.lens.address}
          />
        </div>
      ))}
      {model.risks.map(({ risk, id, checks }) => (
        <div data-node-id={id} key={id}>
          {renderText(risk.heading, risk.heading_tree)}
          <RiskDetails checks={checks} risk={risk} renderText={renderText} />
          <LensControl {...controls} target={{ address: risk.address, kind: "risk" }} />
        </div>
      ))}
      {actions}
    </article>
  );
}

function ChainDisclosure({
  api,
  issueKey,
  name,
  renderText,
  seed,
  stoppedAt,
}: {
  readonly api: LensApi;
  readonly issueKey: string;
  readonly name: LensNameLookup | undefined;
  readonly renderText: LensTextRenderer;
  readonly seed: string;
  readonly stoppedAt: LensChip | null;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLElement>(null);
  const read = useQuery({ ...lensChainQuery(seed, api), enabled: open });
  const models = read.data === undefined ? [] : projectLensChain(read.data, issueKey, name);
  const follow = (address: string) => {
    const target = [...(panel.current?.querySelectorAll<HTMLElement>("[data-lens-id]") ?? [])].find(
      (item) => item.dataset.lensId === lensNodeId(address)
    );
    target?.focus();
  };
  return (
    <div className="my-2 min-w-0" data-lens-chain="">
      {stoppedAt === null ? null : (
        <p className={`m-0 text-xs ${pageMutedText}`}>
          <span {...pageChrome}>{LENS_WORDS.chainCut}: </span>
          <LensLinks chips={[stoppedAt]} />
        </p>
      )}
      <button
        aria-expanded={open}
        className={pageHeaderControl}
        onClick={() => setOpen((shown) => !shown)}
        ref={trigger}
        type="button"
        {...pageChrome}
      >
        {LENS_WORDS.wholeChain}
      </button>
      {open ? (
        <section
          aria-label={LENS_WORDS.chainTitle}
          className="my-2 min-w-0"
          data-lens-chain-view=""
          ref={panel}
        >
          <button
            className={pageHeaderControl}
            onClick={() => {
              trigger.current?.focus();
              setOpen(false);
            }}
            type="button"
            {...pageChrome}
          >
            {CONTROL_LABELS.close}
          </button>
          {read.data === undefined ? (
            read.isError ? (
              <FailedReadLine
                message={
                  read.error instanceof ApiError && read.error.status === 404
                    ? LENS_WORDS.chainGone
                    : LENS_WORDS.chainFailed
                }
                onRetry={() => {
                  void read.refetch();
                }}
                retrying={read.isFetching}
              />
            ) : (
              <p role="status" {...pageChrome}>
                {LENS_WORDS.chainLoading}
              </p>
            )
          ) : (
            models.map((model) => (
              <article
                className="my-3 min-w-0 [overflow-wrap:anywhere]"
                data-lens-id={model.id}
                key={model.id}
                tabIndex={-1}
              >
                <LensWords model={model} renderText={renderText} />
                <LensAttribution author={model.author} time={model.time} />
                {model.on === null ? null : (
                  <p className="m-0">
                    <span {...pageChrome}>{LENS_WORDS.readNode}: </span>
                    <LensLinks chips={[model.on]} />
                  </p>
                )}
                <LensTriggers model={model} onFollow={follow} />
                {model.findings.map(({ finding, id }) => (
                  <div data-node-id={id} key={id}>
                    {renderText(finding.text, finding.text_tree)}
                  </div>
                ))}
                {model.risks.map(({ risk, id, checks }) => (
                  <div data-node-id={id} key={id}>
                    {renderText(risk.heading, risk.heading_tree)}
                    <RiskDetails checks={checks} risk={risk} renderText={renderText} />
                  </div>
                ))}
              </article>
            ))
          )}
        </section>
      ) : null}
    </div>
  );
}
