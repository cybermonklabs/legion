import type { AskOptionWithTrees } from "@legion/contracts";
import { type ReactNode, useId } from "react";
import type { TextSource } from "../refs/text-references";
import { AskRecordRow, settledInk } from "./AskOptionRow";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, markdownText } from "./ask-text";

export function AskOptionList({
  bare = false,
  children,
  heading,
  label = ASK_RECORD_WORDS.options,
  options,
  palette = "main",
  quiet = false,
  renderText = markdownText,
  rowClassName,
  selected,
  source,
  spaced = true,
}: {
  bare?: boolean;
  children?: ((at: number, label: ReactNode) => ReactNode) | undefined;
  heading?: string;
  label?: string;
  options: AskOptionWithTrees[];
  palette?: AskPalette;
  quiet?: boolean;
  renderText?: AskTextRenderer;
  rowClassName?: string;
  selected: readonly string[];
  source?: TextSource;
  spaced?: boolean;
}): ReactNode {
  const headingId = useId();
  if (options.length === 0) {
    return null;
  }
  const list = (
    <ul
      aria-label={heading === undefined ? label : undefined}
      aria-labelledby={heading === undefined ? undefined : headingId}
      className={
        bare
          ? "grid grid-cols-[minmax(0,1fr)] gap-x-3 gap-y-2 @min-[30rem]/ask-options:grid-cols-[fit-content(40%)_minmax(0,1fr)]"
          : quiet
            ? "mt-1"
            : "mt-2 space-y-1"
      }
    >
      {options.map((option, at) => (
        <AskRecordRow
          bare={bare}
          className={rowClassName}
          // biome-ignore lint/suspicious/noArrayIndexKey: a list written in is known by the place of each option, whose words change with each key
          key={children === undefined ? option.label : at}
          option={option}
          palette={palette}
          quiet={quiet}
          renderText={renderText}
          selected={selected.includes(option.label)}
          source={source}
        >
          {children === undefined ? undefined : (label) => children(at, label)}
        </AskRecordRow>
      ))}
    </ul>
  );
  if (!bare) return list;
  return (
    <div className={spaced ? "@container/ask-options mt-3" : "@container/ask-options"}>
      {heading === undefined ? null : (
        <p className={`mb-1 text-xs ${settledInk[palette]}`} id={headingId}>
          {heading}
        </p>
      )}
      {list}
    </div>
  );
}
