import type { ConstraintRead } from "@legion/contracts";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { OutlineHost } from "../outline/outline-source";
import { authorText, pageChrome } from "../page-structure";
import { LENS_WORDS } from "../page-words";
import { LensControl, type LensControlProps } from "./LensControl";
import { LensAttribution, LensRow, type LensTextRenderer, renderLensText } from "./LensRow";
import { constraintWords, type LensChip } from "./lens-model";

/** Graph draws constraints as roots. A lens on one cannot admit it into another view. */
export function ConstraintList({
  constraints,
  controls,
  renderActions,
  renderText = renderLensText,
  view,
}: {
  readonly constraints: readonly ConstraintRead[];
  readonly controls: Omit<LensControlProps, "target" | "view">;
  readonly renderActions?: (constraint: ConstraintRead) => ReactNode;
  readonly renderText?: LensTextRenderer;
  readonly view: OutlineHost;
}): ReactNode {
  if (view !== "graph") return null;
  return constraints.map((constraint) => (
    <LensRow
      actions={
        renderActions?.(constraint) ?? (
          <LensControl
            {...controls}
            target={{ address: constraint.address, kind: "constraint" }}
            view={view}
          />
        )
      }
      address={constraint.address}
      attribution={<LensAttribution author={constraint.author} time={constraint.created_at} />}
      context={
        <div>
          {constraint.reference === null ? null : (
            <div>
              <span {...pageChrome}>{LENS_WORDS.source}: </span>
              {renderText(constraint.reference, constraint.reference_tree)}
            </div>
          )}
          {constraint.value === null ? null : (
            <div>
              <span {...pageChrome}>{LENS_WORDS.value}: </span>
              {renderText(constraint.value, constraint.value_tree)}
            </div>
          )}
          {constraint.taken_where === null ? null : (
            <div>
              <span {...pageChrome}>{LENS_WORDS.takenWhere}: </span>
              {renderText(constraint.taken_where, constraint.taken_where_tree)}
            </div>
          )}
        </div>
      }
      id={constraint.id}
      key={constraint.id}
      kind="constraint"
      level={1}
      state={constraint.state}
      visibility={constraint.visibility}
      words={renderText(
        constraintWords(constraint),
        constraint.standard_tree ?? constraint.measurement_tree
      )}
    />
  ));
}

/** The host supplies bound edges and resolved words from its shared read, not a second store. */
export function ConstrainedBy({
  constraints,
  onOpenNode,
  view,
}: {
  readonly constraints: readonly LensChip[];
  readonly onOpenNode?: (address: string) => void;
  readonly view: OutlineHost;
}): ReactNode {
  if (
    constraints.length === 0 ||
    (view !== "conversation" && view !== "graph" && view !== "spec")
  ) {
    return null;
  }
  return (
    <div className="flex min-w-0 flex-wrap items-baseline gap-x-2" data-constrained-by="">
      <span {...pageChrome}>{LENS_WORDS.constrainedBy}</span>
      {constraints.map((constraint) =>
        constraint.catalogue === true ? (
          <span key={constraint.address} {...authorText}>
            {constraint.words}
          </span>
        ) : onOpenNode !== undefined ? (
          <button
            className="text-left underline underline-offset-2"
            key={constraint.address}
            onClick={() => onOpenNode(constraint.address)}
            type="button"
            {...authorText}
          >
            {constraint.words}
          </button>
        ) : constraint.href !== undefined ? (
          <Link
            className="underline underline-offset-2"
            key={constraint.address}
            to={constraint.href}
            {...authorText}
          >
            {constraint.words}
          </Link>
        ) : (
          <span key={constraint.address} {...authorText}>
            {constraint.words}
          </span>
        )
      )}
    </div>
  );
}
