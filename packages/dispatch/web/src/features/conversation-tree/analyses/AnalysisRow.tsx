import type { DisplayTree } from "@legion/contracts";
import type { LensRead, RiskRead } from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { api } from "../../../api/client";
import { LoadingLine } from "../../../components/LoadingLine";
import { Timestamp } from "../../../components/list/age";
import { QueryError } from "../../../components/QueryError";
import { PagePalette } from "../../../components/tooltips";
import { shortCommit } from "../../../lib/commits";
import { StateWord } from "../../issue-page/RowLabel";
import { MarkdownBody } from "../../refs/MarkdownBody";
import { WHOLE_TEXT } from "../../refs/task-comments";
import { firstLineIn, type TreeRow } from "../assemble";
import { type DecidedShape, useDecidedShape } from "../TreeDecided";
import { Field } from "../TreeField";
import { NodeActor } from "../tree-names";
import { TREE_WORDS } from "../tree-words";
import type { Analysis } from "./analysis-nodes";
import { resultState } from "./check-results";

const WORDS = TREE_WORDS.analyses;

interface Named {
  readonly address: string;
  readonly row: string | undefined;
  readonly words: string;
}

export function lensChainQuery(address: string) {
  return queryOptions({
    gcTime: Number.POSITIVE_INFINITY,
    queryFn: () => api.getLensChain(address),
    queryKey: ["lens-chain", address] as const,
    refetchOnWindowFocus: false,
    staleTime: Number.POSITIVE_INFINITY,
  });
}

function listed(addresses: readonly string[] | null | undefined): readonly string[] {
  if (!Array.isArray(addresses)) return [];
  return addresses.filter((address) => typeof address === "string");
}

function namedIn(shape: DecidedShape | null, address: string, fallback: string): Named {
  const id = shape?.tree.byAddress.get(address);
  const row = id === undefined ? undefined : shape?.tree.rows.get(id);
  if (shape === null || row === undefined) return { address, row: undefined, words: fallback };
  const words =
    row.analysis?.kind === "lens"
      ? (row.analysis.lens.kind?.words ?? fallback)
      : firstLineIn(shape.tree, row);
  return { address, row: row.id, words };
}

function Text({
  near,
  text,
  tree,
}: {
  readonly near: boolean;
  readonly text: string;
  readonly tree: DisplayTree | undefined;
}): ReactNode {
  return near ? (
    <MarkdownBody markdown={text} taskComments={WHOLE_TEXT} tree={tree} />
  ) : (
    <span className="whitespace-pre-wrap">{text}</span>
  );
}

function Links({
  names,
  shape,
}: {
  readonly names: readonly Named[];
  readonly shape: DecidedShape | null;
}): ReactNode {
  return names.map(({ address, row, words }) => (
    <span className="block" key={address}>
      {row === undefined || shape === null ? (
        words
      ) : (
        <a
          className="dispatch-inline-link text-page-muted underline decoration-page-hair"
          data-tree-select={row}
          href={shape.hrefOf(row)}
        >
          {words}
        </a>
      )}
    </span>
  ));
}

export function AnalysisWords({
  analysis,
  near,
  row,
}: {
  readonly analysis: Analysis;
  readonly near: boolean;
  readonly row: TreeRow;
}): ReactNode {
  const kind = analysis.kind === "lens" ? analysis.lens.kind : null;
  return (
    <div
      className={`min-w-0 [overflow-wrap:anywhere] ${row.person ? "text-page-ink" : "text-page-words"}`}
      data-tree-analysis={analysis.kind}
    >
      {kind === null ? null : (
        <span className="block font-semibold" data-tree-lens-kind="">
          <Text near={near} text={kind.words} tree={kind.words_tree} />
        </span>
      )}
      {analysis.kind === "result" ? (
        <span className="flex flex-wrap items-baseline gap-x-2">
          <StateWord state={resultState(analysis.result)} />
          <code className="font-mono">{shortCommit(analysis.result.commit_sha)}</code>
          <NodeActor actor={analysis.result.actor} />
          <Timestamp at={analysis.result.created_at} />
        </span>
      ) : analysis.kind === "lens" && analysis.lens.verdict === null ? (
        <span className="block text-page-quiet" data-tree-no-verdict="">
          {WORDS.noVerdict}
        </span>
      ) : (
        <Text near={near} text={row.text} tree={row.tree} />
      )}
    </div>
  );
}

function Chain({
  address,
  shape,
}: {
  readonly address: string;
  readonly shape: DecidedShape | null;
}): ReactNode {
  const chain = useQuery(lensChainQuery(address));
  if (chain.isPending) {
    return (
      <LoadingLine className="py-1 text-xs" tone="quiet">
        {WORDS.chainLoading}
      </LoadingLine>
    );
  }
  if (chain.isError) {
    return (
      <QueryError
        compact
        error={chain.error}
        message={WORDS.chainFailed}
        onRetry={() => chain.refetch()}
        retryLabel={WORDS.readAgain}
        retrying={chain.isFetching}
      />
    );
  }
  const lenses = (chain.data.chains ?? []).flatMap((one) => one.lenses ?? []);
  const names = lenses.map((lens) =>
    namedIn(shape, lens.address, lens.kind?.words ?? TREE_WORDS.kinds.lens)
  );
  return (
    <span className="block py-1" data-tree-chain-lenses="">
      <Links names={names} shape={shape} />
    </span>
  );
}

function LensLines({
  lens,
  shape,
}: {
  readonly lens: LensRead;
  readonly shape: DecidedShape | null;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const by = listed(lens.triggered_by);
  const did = listed(lens.triggered);
  if (by.length === 0 && did.length === 0) return null;
  const named = (address: string) => namedIn(shape, address, TREE_WORDS.kinds.lens);
  return (
    <>
      {by.length === 0 ? null : (
        <Field name={WORDS.triggeredBy}>
          <Links names={by.map(named)} shape={shape} />
        </Field>
      )}
      {did.length === 0 ? null : (
        <Field name={WORDS.triggered}>
          <Links names={did.map(named)} shape={shape} />
        </Field>
      )}
      <div className="col-span-full min-w-0 py-1 text-xs" data-tree-lens-chain={lens.address}>
        <PagePalette>
          <Button aria-expanded={open} onClick={() => setOpen(!open)} variant="link">
            {WORDS.chain}
          </Button>
        </PagePalette>
        {open ? <Chain address={lens.address} shape={shape} /> : null}
      </div>
    </>
  );
}

function RiskLines({
  risk,
  shape,
}: {
  readonly risk: RiskRead;
  readonly shape: DecidedShape | null;
}): ReactNode {
  const prevented = listed(risk.prevented_by);
  return (
    <>
      <Field name={WORDS.earlyWarning}>
        <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{risk.early_warning}</span>
      </Field>
      <Field name={WORDS.prevention}>
        <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{risk.prevention}</span>
      </Field>
      {prevented.length === 0 ? (
        <span
          className="col-span-full min-w-0 py-1 text-xs text-page-failed"
          data-tree-prevented-by-nothing=""
        >
          {WORDS.preventedByNothing}
        </span>
      ) : (
        <Field name={WORDS.preventedBy}>
          <Links
            names={prevented.map((address) => namedIn(shape, address, TREE_WORDS.kinds.check))}
            shape={shape}
          />
        </Field>
      )}
    </>
  );
}

export function AnalysisLines({ analysis }: { readonly analysis: Analysis }): ReactNode {
  const shape = useDecidedShape();
  if (analysis.kind === "lens") return <LensLines lens={analysis.lens} shape={shape} />;
  if (analysis.kind === "risk") return <RiskLines risk={analysis.risk} shape={shape} />;
  return null;
}
