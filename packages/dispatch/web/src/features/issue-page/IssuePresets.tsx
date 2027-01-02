import { PaletteScope, TextButton } from "@legion/design/ui";
import { type KeyboardEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { CountSignal, type CountSignalLine } from "../../components/CountSignal";
import { DisplayMenu } from "../../components/DisplayMenu";
import { keepFocusOnPress } from "../../components/held-press";
import { useWrapWhenFull } from "../../components/list/wrap-when-full";
import { useMediaQuery } from "../../hooks/useDialog";
import { pageHairBorder, pageInkBorder, pagePaperBg } from "../../theme/classes";
import {
  borderTransparent,
  focusVisibleRing,
  pageInkText,
  pageMutedText,
} from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { DetailsControl } from "./DetailsControl";
import {
  DETAILS_IN_VIEW_ROW_QUERY,
  FILTER_ROW_ATTRIBUTE,
  HEADER_SCROLLS_QUERY,
} from "./identity-block";
import { presetPath } from "./issue-address";
import { PageButton } from "./PageButton";
import { pageChrome } from "./page-structure";
import {
  CONTROL_LABELS,
  FILTER_SIGNAL_WORDS,
  PRESET_NAMES,
  PRESET_ORDER,
  type Preset,
} from "./page-words";
import { type Filter, isFilter, type PresetSignal } from "./presets";
import { useShortcutHelpOpener } from "./shortcut-help-opener";

export function IssuePresets({
  active,
  asMenu = false,
  children,
  issueKey,
  signals,
  takePress,
  threads,
}: {
  active: Preset;
  asMenu?: boolean;
  children?: ReactNode;
  issueKey: string;
  signals?: Readonly<Record<Filter, PresetSignal>>;
  takePress?: (preset: Preset, to: string) => boolean;
  threads?: PresetSignal;
}): ReactNode {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const openKeys = useShortcutHelpOpener();
  const oneControl = useMediaQuery(ONE_CONTROL_QUERY) || asMenu;
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  const detailsHere = useMediaQuery(DETAILS_IN_VIEW_ROW_QUERY);
  const [open, setOpen] = useState(false);
  const toggles = useRef<Partial<Record<Preset, HTMLButtonElement | null>>>({});
  const ids = useId();
  const nameId = (preset: Preset) => `${ids}-name-${preset}`;
  const signalId = (preset: Preset) => `${ids}-signal-${preset}`;
  const toggleId = (preset: Preset) => `${ids}-toggle-${preset}`;
  const drawnSignal = (preset: Preset): CountSignalLine | undefined => {
    if (isFilter(preset)) {
      return { name: preset, room: SIGNAL_ROOM[preset], signal: signalWords(signals?.[preset]) };
    }
    return preset === "threads" && threads !== undefined
      ? { name: preset, room: "", signal: signalWords(threads) }
      : undefined;
  };
  const activeSignal = drawnSignal(active);
  const row = useRef<HTMLDivElement>(null);
  const full = useWrapWhenFull(
    row,
    !oneControl,
    [active, ...PRESET_ORDER.map((preset) => JSON.stringify(drawnSignal(preset)?.signal))].join()
  );
  const menu = oneControl || full;

  const press = (preset: Preset) => {
    if (
      preset === "conversation" &&
      active === "conversation" &&
      (pathname === presetPath(issueKey, "conversation") ||
        pathname === buildIssuePath({ key: issueKey, kind: "issue" }))
    ) {
      return;
    }
    const chosen = preset === active && preset !== "conversation" ? "conversation" : preset;
    const to = presetPath(issueKey, chosen);
    if (takePress?.(chosen, to) !== true) navigate(to);
  };
  const walk = (event: KeyboardEvent<HTMLElement>, from: Preset) => {
    const at = PRESET_ORDER.indexOf(from);
    const to = step(event.key, at, PRESET_ORDER.length);
    const next = to === undefined ? undefined : PRESET_ORDER[to];
    if (next === undefined) return;
    event.preventDefault();
    toggles.current[next]?.focus();
  };
  const [stop, setStop] = useState<Preset>(active);
  useEffect(() => setStop(active), [active]);
  const showKeys = () => {
    document
      .querySelector<HTMLElement>(
        `[role="tree"][aria-label="${CONTROL_LABELS.tree}"] [data-node-row][tabindex="0"]`
      )
      ?.focus({ preventScroll: true });
    openKeys?.();
  };

  const keys =
    openKeys === undefined ? null : (
      <PageButton onClick={showKeys}>{CONTROL_LABELS.keys}</PageButton>
    );
  const atTheEnd = <div className="flex shrink-0 items-center gap-2">{keys}</div>;
  const filterRow = { [FILTER_ROW_ATTRIBUTE]: "" };

  if (menu) {
    const choose = (value: string) => {
      const preset = PRESET_ORDER.find((candidate) => candidate === value);
      if (preset !== undefined) press(preset);
    };
    return (
      <div
        className="flex min-w-0 items-center gap-2 py-2 max-[480px]:flex-wrap"
        ref={row}
        {...filterRow}
      >
        {}
        {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only keeps a press on the control inside it from moving the focus, and the control is the keyboard's way in. */}
        <div
          className="relative flex min-w-0 max-[761px]:flex-1 max-[480px]:flex-auto min-[761px]:shrink"
          data-testid="issue-presets"
          onMouseDown={keepFocusOnPress}
        >
          <DisplayMenu
            closeOnChoice
            label={CONTROL_LABELS.presets}
            onOpenChange={setOpen}
            open={open}
            openOnArrow
            sections={[
              {
                id: "view",
                onChange: choose,
                onChosenPress: (value) => {
                  if (value === "conversation") press("conversation");
                },
                options: PRESET_ORDER.map((preset) => ({
                  detail: drawnSignal(preset),
                  label: PRESET_NAMES[preset],
                  value: preset,
                })),
                value: active,
              },
            ]}
            triggerClassName={`ds-press flex h-9 min-w-0 flex-1 items-center justify-between gap-2 rounded-lg border px-3 text-sm font-semibold md:h-7 ${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusVisibleRing}`}
          >
            <span className="flex min-w-0 items-baseline gap-1">
              <span data-preset-name="" {...pageChrome}>
                {PRESET_NAMES[active]}
              </span>
              {activeSignal === undefined ? null : <CountSignal {...activeSignal} />}
            </span>
            <MenuMark />
          </DisplayMenu>
        </div>
        {}
        {children}
        {detailsHere ? <DetailsControl variant="secondary" /> : null}
        {phone ? null : (
          <>
            <span className="flex-1" />
            {atTheEnd}
          </>
        )}
      </div>
    );
  }

  return (
    <div className="flex min-w-0 items-end gap-x-2" ref={row} {...filterRow}>
      <div
        aria-label={CONTROL_LABELS.presets}
        className="flex shrink-0 items-end gap-1"
        data-testid="issue-presets"
        role="toolbar"
      >
        {PRESET_ORDER.map((preset) => {
          const on = preset === active;
          const drawn = drawnSignal(preset);
          const signal = drawn?.signal;
          return (
            // biome-ignore lint/a11y/useKeyWithClickEvents: the button in it is the keyboard's way in, and its click reaches this handler; the label itself takes no focus, so no key reaches it.
            <label
              className={`-mb-px inline-flex shrink-0 cursor-pointer items-baseline whitespace-nowrap border-b-2 py-1 pl-3 text-sm ${
                drawn === undefined ? "pr-4" : "gap-1 pr-3"
              } ${
                on
                  ? `font-semibold ${pageInkText} ${pageInkBorder}`
                  : `${borderTransparent} font-medium ${pageMutedText}`
              }`}
              htmlFor={toggleId(preset)}
              key={preset}
              onClick={(event) => {
                event.preventDefault();
                press(preset);
              }}
              onMouseDown={(event) => event.preventDefault()}
            >
              <PaletteScope name="page">
                <TextButton
                  aria-describedby={signal === undefined ? undefined : signalId(preset)}
                  aria-labelledby={nameId(preset)}
                  aria-pressed={on}
                  id={toggleId(preset)}
                  onFocus={() => setStop(preset)}
                  onKeyDown={(event) => walk(event, preset)}
                  ref={(node) => {
                    toggles.current[preset] = node;
                  }}
                  tabIndex={preset === stop ? 0 : -1}
                  tone="inherit"
                  wrap
                >
                  <span
                    className="flex min-h-6 items-center"
                    data-preset-name=""
                    id={nameId(preset)}
                    {...pageChrome}
                  >
                    {PRESET_NAMES[preset]}
                  </span>
                </TextButton>
              </PaletteScope>
              {drawn === undefined ? null : <CountSignal {...drawn} id={signalId(preset)} />}
            </label>
          );
        })}
      </div>
      <span className="flex-1" />
      <div className="mb-1">{atTheEnd}</div>
    </div>
  );
}

export function drawnPreset(): HTMLElement | null {
  const row = document.querySelector(`[${FILTER_ROW_ATTRIBUTE}]`);
  return (
    row?.querySelector<HTMLElement>('[role="toolbar"] [aria-pressed="true"]') ??
    row?.querySelector("button") ??
    null
  );
}

export function MenuMark(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="inline-block size-[1em] shrink-0 align-middle"
      focusable="false"
      viewBox="0 0 16 16"
    >
      <path d="M4.5 6.5h7L8 10.5z" fill="currentColor" />
    </svg>
  );
}

const ONE_CONTROL_QUERY = "(max-width: 1279px)";

function step(key: string, at: number, count: number): number | undefined {
  if (key === "ArrowRight") return (at + 1) % count;
  if (key === "ArrowLeft") return (at - 1 + count) % count;
  if (key === "Home") return 0;
  if (key === "End") return count - 1;
  return undefined;
}

function signalWords(signal: PresetSignal | undefined): CountSignalLine["signal"] {
  if (signal === undefined) return undefined;
  const { count, flag, unit } = signal;
  return {
    count,
    flag: flag && {
      count: flag.count,
      tone: flag.word === "failing" ? "failed" : "decision",
      words: FILTER_SIGNAL_WORDS[flag.word],
    },
    unit: unit && FILTER_SIGNAL_WORDS[unit],
  };
}

const SIGNAL_ROOM: Readonly<Record<Filter, string>> = {
  decisions: "min-w-[14.5ch]",
  plan: "min-w-[8ch]",
  spec: "min-w-[3ch]",
  verification: "min-w-[12ch]",
};
