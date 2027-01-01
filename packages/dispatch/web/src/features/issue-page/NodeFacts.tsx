import { Button, PaletteScope } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { safeExternalHref } from "../../lib/external-href";
import { pageFailedText, pageMarkBg, pageStateText } from "../../theme/classes";
import { focusVisibleRing, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { DispatchPicture } from "../refs/DispatchPicture";
import { parseNodeReference } from "../refs/routes";
import type { NodeFact } from "./issue-tree";
import { authorText, pageChrome, pressLine } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, nodeFactLabel } from "./page-words";
import { useOutOfTabOrder } from "./RowText";

export function NodeFacts({
  facts,
  tabStops = false,
}: {
  facts: readonly NodeFact[];
  tabStops?: boolean;
}): ReactNode {
  const list = useRef<HTMLDListElement | null>(null);
  useOutOfTabOrder(list, !tabStops && facts.length > 0);
  if (facts.length === 0) return null;
  return (
    <dl className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-x-2 gap-y-1 text-xs" ref={list}>
      {facts.map((fact, index) => (
        <Fact
          fact={fact}
          // biome-ignore lint/suspicious/noArrayIndexKey: a fact has no id of its own
          key={`${fact.name}:${index}`}
          tabStops={tabStops}
        />
      ))}
    </dl>
  );
}

function Fact({ fact, tabStops }: { fact: NodeFact; tabStops: boolean }): ReactNode {
  const firstLine = fact.draw === "command" ? "xl:any-pointer-coarse:self-baseline" : "";
  return (
    <>
      <dt className={`min-w-0 break-words ${pageQuietText} ${firstLine}`} {...pageChrome}>
        {nodeFactLabel(fact.name)}
      </dt>
      <dd className={`m-0 min-w-0 ${firstLine}`}>
        <FactValue fact={fact} tabStops={tabStops} />
      </dd>
    </>
  );
}

function FactValue({ fact, tabStops }: { fact: NodeFact; tabStops: boolean }): ReactNode {
  if (fact.value === "") {
    return (
      <span className={pageQuietText} {...pageChrome}>
        —
      </span>
    );
  }
  if (fact.draw === "command") {
    return <Command command={fact.value} tabStops={tabStops} />;
  }
  if (fact.draw === "picture") {
    return <Picture reference={fact.value} />;
  }
  const href = fact.href === undefined ? null : safeExternalHref(fact.href);
  if (href !== null) {
    return (
      <a
        className={`block min-w-0 break-words underline ${pageMutedText} ${focusVisibleRing}`}
        href={href}
        rel="noreferrer"
        tabIndex={tabStops ? undefined : -1}
        target="_blank"
        {...(fact.draw === "word" ? pageChrome : authorText)}
      >
        {fact.value}
      </a>
    );
  }
  return (
    <span
      className={`block min-w-0 break-words ${pageMutedText}`}
      {...(fact.draw === "word" ? pageChrome : authorText)}
    >
      {fact.value}
    </span>
  );
}

function Command({ command, tabStops }: { command: string; tabStops: boolean }): ReactNode {
  const { copy, status } = useCopyFeedback();
  return (
    <span className="flex min-w-0 items-start gap-1 xl:any-pointer-coarse:items-baseline">
      <code
        className={`min-w-0 flex-1 rounded-md px-1 font-mono break-all whitespace-pre-wrap ${pageMarkBg} ${pageMutedText}`}
        data-node-command=""
        {...authorText}
      >
        {command}
      </code>
      <PaletteScope name="page">
        <span className={pressLine}>
          <Button
            aria-label={CONTROL_LABELS.copy_command}
            onClick={() => copy(command)}
            tabIndex={tabStops ? undefined : -1}
            variant="link"
            {...pageChrome}
          >
            {CONTROL_LABELS.copy}
          </Button>
        </span>
      </PaletteScope>
      {status === "idle" ? null : (
        <span
          aria-live="polite"
          className={`shrink-0 ${status === "copied" ? pageStateText.passed : pageFailedText}`}
          {...pageChrome}
        >
          {status === "copied" ? ANSWER_LINES.copied : ANSWER_LINES.copy_failed}
        </span>
      )}
    </span>
  );
}

function Picture({ reference }: { reference: string }): ReactNode {
  const route = parseNodeReference(reference);
  if (route === undefined) {
    return (
      <span className={`block min-w-0 break-all ${pageMutedText}`} {...authorText}>
        {reference}
      </span>
    );
  }
  return (
    <span className="block min-w-0" {...authorText}>
      <DispatchPicture caption="" route={route} variant="block" />
    </span>
  );
}
