import type { ReferenceReading } from "@legion/contracts";
import { type ReactNode, type RefObject, useLayoutEffect, useMemo, useState } from "react";

import { type HeldPress, useHeldThroughPress } from "../../hooks/useHeldThroughPress";
import { useSettled } from "../../hooks/useSettled";
import {
  badgeMed,
  controlHoverBorder,
  referencePillBorder,
  surfaceRecessedBg,
} from "../../theme/classes";
import { DraftNaming } from "../refs/agent-registry";
import { draftReading, useLoadedEngine } from "../refs/parsed-references";
import { inLinkWords } from "../refs/party-references";
import { RefLink } from "../refs/RefLink";
import { issueSummaryQuery, summarySpec, useReferenceQuery } from "../refs/reference-queries";
import { RecordIssue } from "../refs/role-holders";
import { type DispatchReferenceRoute, referenceHref } from "../refs/routes";
import { documentSourceOf, readTextReferences, type TextSource } from "../refs/text-references";
import { SEARCH_DEBOUNCE_MS } from "../refs/useRefPicker";
import { useTextReferences } from "../refs/useTextReferences";
import type { ComposerAnchor, ComposerOwner, ReplyTarget } from "./composer-model";

interface ReferencePill {
  readonly address: boolean;
  readonly href: string;
  readonly issue: string | undefined;
  readonly reads: ReferenceReading;
  readonly reference: string;
  readonly route: DispatchReferenceRoute;
  readonly text: string;
}

export type DraftSource = TextSource | { readonly needsSpecOf: string } | undefined;

export function draftSource(
  owner: ComposerOwner,
  replyTo: ReplyTarget | null,
  anchor: ComposerAnchor | undefined
): DraftSource {
  if (owner.kind === "session") return undefined;
  if (owner.kind === "artifact") {
    return { document: owner.artifactId, id: owner.artifactId, issue: undefined, kind: "artifact" };
  }
  if (replyTo?.parentKind === "comment") {
    return {
      document: replyTo.questionDocument,
      id: replyTo.id,
      issue: owner.issueKey,
      kind: "comment",
    };
  }
  if (replyTo === null && anchor !== undefined) {
    return {
      document: anchor.artifact,
      id: anchor.artifact,
      issue: owner.issueKey,
      kind: "artifact",
    };
  }
  return { needsSpecOf: owner.issueKey };
}

export function useDraftPills(draft: string, source: DraftSource): readonly ReferencePill[] {
  const text = useSettled(draft, draft === "" ? 0 : SEARCH_DEBOUNCE_MS);
  const writesQuestion = useMemo(
    () => readTextReferences(text, {}, { wholeText: true }).needs.questions,
    [text]
  );
  const specOf =
    source !== undefined && "needsSpecOf" in source && writesQuestion
      ? source.needsSpecOf
      : undefined;
  const issueSummary = useReferenceQuery(
    specOf === undefined ? undefined : issueSummaryQuery(specOf)
  );
  const { reading } = useTextReferences(
    text,
    source !== undefined && "needsSpecOf" in source
      ? documentSourceOf(summarySpec(issueSummary?.data)?.id, source.needsSpecOf)
      : source,
    { wholeText: true }
  );
  const issue =
    source === undefined ? undefined : "needsSpecOf" in source ? source.needsSpecOf : source.issue;
  const { engine } = useLoadedEngine();
  return useMemo(() => {
    if (engine === undefined) return [];
    const pills: ReferencePill[] = [];
    const seen = new Set<string>();
    for (const found of reading.references) {
      if (
        found.reference === undefined ||
        found.route === undefined ||
        found.inCode ||
        inLinkWords(text, found) ||
        seen.has(found.reference)
      ) {
        continue;
      }
      const drawn = draftReading(engine, text, { ...found, route: found.route });
      const href = referenceHref(found.route);
      if (drawn.picture || href === undefined) {
        continue;
      }
      seen.add(found.reference);
      pills.push({
        address: found.form === "address",
        href,
        issue,
        reads: drawn.reads,
        reference: found.reference,
        route: found.route,
        text: drawn.words,
      });
    }
    return pills;
  }, [engine, issue, text, reading]);
}

function DraftReferencePill({ pill }: { pill: ReferencePill }): ReactNode {
  const [anchor, setAnchor] = useState<HTMLAnchorElement | null>(null);
  return (
    <a
      className={`rounded-full border px-2 py-1 text-xs font-medium ${referencePillBorder} ${surfaceRecessedBg} ${badgeMed.text} ${controlHoverBorder}`}
      href={pill.href}
      ref={setAnchor}
    >
      <RecordIssue.Provider value={pill.issue}>
        <RefLink
          address={pill.address}
          anchor={anchor ?? undefined}
          reads={pill.reads}
          route={pill.route}
          text={pill.text}
        />
      </RecordIssue.Provider>
    </a>
  );
}

export function DraftPills({
  holdOn,
  pills,
}: {
  holdOn: RefObject<((press: HeldPress) => void) | undefined>;
  pills: readonly ReferencePill[];
}): ReactNode {
  const { drawn, holdThroughPress } = useHeldThroughPress(pills);
  useLayoutEffect(() => {
    holdOn.current = holdThroughPress;
    return () => {
      holdOn.current = undefined;
    };
  });
  if (drawn.length === 0) return null;
  return (
    <DraftNaming.Provider value={JSON.stringify(drawn.map((pill) => pill.reference))}>
      <section aria-label="References" className="flex flex-wrap gap-2">
        {drawn.map((pill) => (
          <DraftReferencePill key={pill.reference} pill={pill} />
        ))}
      </section>
    </DraftNaming.Provider>
  );
}
