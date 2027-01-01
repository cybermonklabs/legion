import { Button, Kbd } from "@legion/design/ui";
import { type KeyboardEvent, type ReactNode, type RefObject, useId, useRef } from "react";

import { Chip } from "../../components/Chip";
import { CONTROL } from "../../components/control-names";
import { type FilterChip, filterChips } from "../../components/filter-chips";
import { ARM_ON_PRESS, useFocusPlace } from "../../components/focus-place";
import type { FilterTriggerProps } from "../../components/list/ControlRow";
import { PanelTrigger } from "../../components/PanelTrigger";
import { useFitTextarea } from "../../hooks/useFitTextarea";
import {
  bgTransparent,
  focusWithinBorder,
  surfaceMutedHoverBg,
  tableFilterActive,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  borderTransparent,
  focusVisibleRing,
  surfaceBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { BarHint } from "../going/plan-card/usePlanBar";
import { RunControls, type RunControlsModel } from "../going/RunControls";
import { scopeWords } from "./bar-scope";
import type { BarScopeChip } from "./useBarScope";

const FILTER_WORD = "Filters";

const NO_CHIPS: readonly FilterChip[] = [];

const SIDE = "flex min-h-[30px] shrink-0 items-center gap-1 self-start touch-floor:min-h-11";

const FILTER_LOOK = `inline-flex shrink-0 items-center rounded-md border px-2 text-xs font-medium whitespace-nowrap outline-none focus-visible:ring-2 ${focusVisibleRing}`;

function PanelChips({ chips }: { readonly chips: readonly FilterChip[] }): ReactNode {
  const list = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    () => list.current,
    () => null
  );
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which chip of the list took the focus, for the hand-off when a commit takes that chip away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the list (`armOnPress`), so the list needs no role of its own.
    <div
      className="flex w-full flex-col items-start gap-2"
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={list}
    >
      {filterChips(chips, "compact")}
    </div>
  );
}

function ScopeChip({
  chip,
  describes,
  onWiden,
}: {
  readonly chip: BarScopeChip;
  readonly describes: string;
  readonly onWiden: () => void;
}): ReactNode {
  const words = (
    <span data-testid="search-scope" id={describes}>
      <span className="sr-only">Acting on </span>
      {scopeWords(chip.scope)}
    </span>
  );
  if (chip.widen === undefined) {
    return (
      <span
        className={`inline-flex h-7 max-w-60 min-w-0 items-center rounded-md border px-2 text-xs font-medium ${borderDefault} ${textSecondaryOnSurface}`}
        title={scopeWords(chip.scope)}
      >
        <span className="truncate">{words}</span>
      </span>
    );
  }
  const widen = chip.widen;
  return (
    <Chip
      aria-label={`Act on the whole project, not ${scopeWords(chip.scope)}`}
      onClick={() => {
        widen();
        onWiden();
      }}
      removable
      size="compact"
      title={scopeWords(chip.scope)}
    >
      {words}
    </Chip>
  );
}

export interface BarBoxProps {
  readonly chips?: readonly FilterChip[];
  readonly combobox?: {
    readonly activeId: string | undefined;
    readonly controls: string;
    readonly expanded: boolean;
  };
  readonly filter?: FilterTriggerProps | undefined;
  readonly inputRef: RefObject<HTMLTextAreaElement | null>;
  readonly label: string;
  readonly onChange: (value: string) => void;
  readonly onKeyDown: (event: KeyboardEvent<HTMLTextAreaElement>) => void;
  readonly onStop: (() => void) | undefined;
  readonly placeholder: string;
  readonly scope: BarScopeChip | undefined;
  readonly value: string;
}

export function BarBox({
  chips = NO_CHIPS,
  combobox,
  filter,
  inputRef,
  label,
  onChange,
  onKeyDown,
  onStop,
  placeholder,
  scope,
  value,
}: BarBoxProps): ReactNode {
  const scopeId = useId();
  const toBox = () => inputRef.current?.focus();
  useFitTextarea(inputRef, value);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the frame only hands a press on its padding to the box; the box and the chips take the keys.
    <div
      className={`flex min-w-0 items-start gap-1 rounded-lg border p-1 ${borderStrong} ${surfaceBg} ${focusWithinBorder}`}
      data-control={CONTROL.controlRow}
      onMouseDown={(event) => {
        if (event.target !== event.currentTarget) return;
        event.preventDefault();
        toBox();
      }}
    >
      {scope === undefined && chips.length === 0 ? null : (
        <div className={`${SIDE} min-w-0 flex-wrap`}>
          {scope === undefined ? null : (
            <ScopeChip chip={scope} describes={scopeId} onWiden={toBox} />
          )}
          {filterChips(
            chips.map((chip) => ({
              ...chip,
              remove: () => {
                chip.remove();
                toBox();
              },
            })),
            "compact"
          )}
        </div>
      )}
      {/* biome-ignore lint/plugin/native-control: the command bar's box is a combobox whose text runs to several lines; the shared Textarea takes no combobox role, no active option and no class to sit in the bar's frame. */}
      <textarea
        {...(combobox === undefined
          ? {}
          : {
              "aria-activedescendant": combobox.activeId,
              "aria-controls": combobox.controls,
              "aria-expanded": combobox.expanded,
              "data-control": CONTROL.searchBox,
              role: "combobox",
            })}
        aria-describedby={scope === undefined ? undefined : scopeId}
        aria-label={label}
        className={`max-h-[calc(6lh+8px)] min-h-[30px] min-w-0 flex-1 resize-none overflow-y-auto px-2 py-1 text-sm leading-prose outline-none field-sizing-content touch-floor:py-3 ${bgTransparent} ${textPrimaryOnSurface}`}
        onChange={(event) => onChange(event.target.value)}
        onKeyDown={onKeyDown}
        placeholder={placeholder}
        ref={inputRef}
        rows={1}
        spellCheck={false}
        value={value}
      />
      {filter === undefined ? null : <FilterButton chips={chips} filter={filter} />}
      {onStop === undefined ? null : (
        <div className={SIDE}>
          <Button
            onClick={() => {
              onStop();
              toBox();
            }}
            onMouseDown={(event) => event.preventDefault()}
            variant="secondary-compact"
          >
            Stop
          </Button>
        </div>
      )}
    </div>
  );
}

const HINT = `text-xs ${textMutedOnSurface}`;

function EnterHint({ hint }: { readonly hint: BarHint }): ReactNode {
  if (hint.enter === false) return hint.words;
  return (
    <>
      <Kbd>Enter</Kbd> {hint.words}
    </>
  );
}

export function BoxFoot({
  controls,
  hint,
}: {
  readonly controls: RunControlsModel | undefined;
  readonly hint: BarHint | undefined;
}): ReactNode {
  const said =
    hint === undefined ? undefined : (
      <span className={HINT} data-bar-hint="">
        <EnterHint hint={hint} />
      </span>
    );
  if (controls !== undefined) return <RunControls controls={controls} end={said} />;
  return said === undefined ? null : <p className="mt-1 min-h-4 text-right">{said}</p>;
}

function FilterButton({
  chips,
  filter,
}: {
  readonly chips: readonly FilterChip[];
  readonly filter: FilterTriggerProps;
}): ReactNode {
  const count = filter.count ?? 0;
  const fields = filter.children;
  return (
    <div className={SIDE}>
      <PanelTrigger
        {...filter}
        appearance={{
          kind: "class",
          className: `${FILTER_LOOK} ${count > 0 ? `${borderTransparent} ${tableFilterActive}` : `${borderDefault} ${textMutedOnSurface} ${surfaceMutedHoverBg}`}`,
        }}
        count={count > 0 ? count : undefined}
        label={FILTER_WORD}
        size="compact"
      >
        {(close) => (
          <>
            {chips.length === 0 ? null : <PanelChips chips={chips} />}
            {fields(close)}
          </>
        )}
      </PanelTrigger>
    </div>
  );
}
