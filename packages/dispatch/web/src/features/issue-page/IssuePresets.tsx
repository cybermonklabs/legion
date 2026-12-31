import {
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { DisplayMenu, type DisplayMenuOption } from "../../components/DisplayMenu";
import { observeStrip } from "../../hooks/observe-strip";
import {
  pageDecisionText,
  pageFailedText,
  pageHairBorder,
  pageInkBorder,
  pagePaperBg,
} from "../../theme/classes";
import {
  borderTransparent,
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { keepFocusOnPress } from "../conversation/MentionComposer";
import { buildIssuePath } from "../refs/page-routes";
import { useMediaQuery } from "../shell/useDialog";
import { useFocusKeeper } from "./focus-keeper";
import { FILTER_ROW_ATTRIBUTE, HEADER_SCROLLS_QUERY } from "./identity-block";
import { presetPath } from "./issue-address";
import { PageButton } from "./PageButton";
import { authorText, pageChrome } from "./page-structure";
import {
  CONTROL_LABELS,
  FILTER_SIGNAL_WORDS,
  PRESET_NAMES,
  PRESET_ORDER,
  type Preset,
} from "./page-words";
import { type Filter, isFilter, type PresetSignal } from "./presets";
import { useShortcutHelpOpener } from "./shortcut-help-opener";

const ONE_CONTROL_QUERY = "(max-width: 1279px)";
const VIEW_GAP = "gap-2";
const VIEW_CONTROL =
  "inline-flex shrink-0 items-baseline gap-1.5 whitespace-nowrap border-b-2 px-2 pt-[7px] pb-1.5 text-sm leading-5";
const COUNT = `text-xs leading-4 font-medium ${pageQuietText}`;
const MORE = "More";
const MORE_LOOK = `${VIEW_CONTROL} ${borderTransparent} ${pageMutedText} font-medium`;
const CHOOSER_LOOK = `flex min-w-0 flex-1 items-center justify-between gap-2 rounded-lg border px-3 py-1.5 text-sm leading-5 font-semibold ${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusVisibleRing}`;

function viewLook(active: boolean): string {
  return `${VIEW_CONTROL} ${
    active
      ? `font-semibold ${pageInkText} ${pageInkBorder}`
      : `font-medium ${pageMutedText} ${borderTransparent}`
  }`;
}

function fitViews(room: number, gap: number, widths: readonly number[], more: number): number {
  const full = widths.reduce((total, width) => total + width, 0) + gap * (widths.length - 1);
  if (full <= room) return widths.length;
  let occupied = more;
  for (const [index, width] of widths.entries()) {
    occupied += gap + width;
    if (occupied > room) return index;
  }
  return widths.length;
}

/** Shows the views in order, followed by More when needed, then Keys. */
export function IssuePresets({
  active,
  issueKey,
  outline,
  signals,
  takePress,
  threads,
}: {
  active: Preset;
  issueKey: string;
  outline?: ReactNode;
  signals?: Readonly<Record<Filter, PresetSignal>>;
  takePress?: (preset: Preset, to: string) => boolean;
  threads?: PresetSignal;
}): ReactNode {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const openKeys = useShortcutHelpOpener();
  const wide = !useMediaQuery(ONE_CONTROL_QUERY) && outline === undefined;
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  const room = useRef<HTMLDivElement>(null);
  const measure = useRef<HTMLDivElement>(null);
  const toggles = useRef<Partial<Record<Preset, HTMLButtonElement | null>>>({});
  const [limit, setLimit] = useState<number>(PRESET_ORDER.length);
  const [stop, setStop] = useState<Preset>(active);
  const ids = useId();
  const narrow = !wide || limit === 0;
  const visible = PRESET_ORDER.slice(0, limit);
  const overflow = PRESET_ORDER.slice(limit);
  const tabStop = visible.includes(stop) ? stop : visible[0];

  useEffect(() => setStop(active), [active]);
  useLayoutEffect(() => {
    const frame = room.current;
    const strip = measure.current;
    if (!wide || frame === null || strip === null) return;
    const fit = () => {
      const available = frame.getBoundingClientRect().width;
      if (available <= 0) return;
      const widths = Array.from(strip.children, (control) => control.getBoundingClientRect().width);
      const more = widths.pop();
      if (more === undefined || widths.length !== PRESET_ORDER.length) return;
      const gap = Number.parseFloat(getComputedStyle(strip).columnGap) || 0;
      setLimit(fitViews(available, gap, widths, more));
    };
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(fit);
    sizes?.observe(frame);
    const stopObserving = observeStrip(strip, fit, {
      characterData: true,
      childList: true,
      subtree: true,
    });
    fit();
    return () => {
      sizes?.disconnect();
      stopObserving();
    };
  }, [wide]);
  useFocusKeeper(room, [
    ({ root }) =>
      root.querySelector<HTMLElement>("[data-preset-chooser] button") ??
      root.querySelector<HTMLElement>('button[data-preset][tabindex="0"]'),
  ]);

  const drawnSignal = (preset: Preset): DrawnSignal | undefined => {
    if (isFilter(preset)) return { preset, signal: signals?.[preset] };
    return preset === "threads" && threads !== undefined ? { preset, signal: threads } : undefined;
  };
  const activeSignal = drawnSignal(active);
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
  const choose = (value: string) => {
    const preset = PRESET_ORDER.find((candidate) => candidate === value);
    if (preset !== undefined) press(preset);
  };
  const walk = (event: KeyboardEvent<HTMLElement>, from: Preset) => {
    const to = step(event.key, visible.indexOf(from), visible.length);
    const next = to === undefined ? undefined : visible[to];
    if (next === undefined) return;
    event.preventDefault();
    toggles.current[next]?.focus({ preventScroll: true });
  };
  const showKeys = () => {
    document
      .querySelector<HTMLElement>(
        `[role="tree"][aria-label="${CONTROL_LABELS.tree}"] [data-node-row][tabindex="0"]`
      )
      ?.focus({ preventScroll: true });
    openKeys?.();
  };
  const chooser = (presets: readonly Preset[], compact: boolean) => (
    <PresetChooser
      active={active}
      choose={choose}
      compact={compact}
      key={compact ? "more" : "all"}
      options={presets.map((preset) => {
        const drawn = drawnSignal(preset);
        return {
          detail: compact ? (
            <ViewCount count={drawn?.signal?.count} preset={preset} />
          ) : drawn === undefined ? undefined : (
            <Signal preset={drawn.preset} signal={drawn.signal} />
          ),
          label: PRESET_NAMES[preset],
          value: preset,
        };
      })}
      trigger={
        compact ? undefined : (
          <>
            <span className="flex min-w-0 items-baseline gap-1.5">
              <span data-preset-name="" {...pageChrome}>
                {PRESET_NAMES[active]}
              </span>
              {activeSignal === undefined ? null : (
                <Signal preset={activeSignal.preset} signal={activeSignal.signal} />
              )}
            </span>
            <MenuMark />
          </>
        )
      }
    />
  );
  const filterRow = { [FILTER_ROW_ATTRIBUTE]: "" };
  return (
    <div
      className={`flex min-w-0 ${narrow ? "items-center gap-2 py-2" : "items-end gap-2"}`}
      {...filterRow}
    >
      <div
        className={
          wide
            ? "relative min-w-0 flex-1"
            : "relative flex min-w-0 max-[761px]:flex-1 min-[761px]:shrink"
        }
        ref={room}
      >
        {wide ? (
          <div
            aria-hidden="true"
            className="pointer-events-none invisible absolute inset-x-0 top-0 h-0 overflow-hidden"
          >
            <div className={`flex w-max ${VIEW_GAP}`} ref={measure}>
              {PRESET_ORDER.map((preset) => {
                const count = drawnSignal(preset)?.signal?.count;
                return (
                  <span className={viewLook(preset === active)} key={preset}>
                    <span {...pageChrome}>{PRESET_NAMES[preset]}</span>
                    <ViewCount count={count} />
                  </span>
                );
              })}
              <span className={MORE_LOOK}>{MORE}</span>
            </div>
          </div>
        ) : null}
        <div className={`flex min-w-0 flex-1 items-end ${VIEW_GAP}`} data-testid="issue-presets">
          {narrow ? chooser(PRESET_ORDER, false) : (
            <>
              <div
                aria-label={CONTROL_LABELS.presets}
                className={`flex shrink-0 ${VIEW_GAP}`}
                role="toolbar"
              >
                {visible.map((preset) => {
                  const signal = drawnSignal(preset)?.signal;
                  const description =
                    signal?.unit === undefined
                      ? signal?.count.toString()
                      : `${signal.count} ${FILTER_SIGNAL_WORDS[signal.unit]}`;
                  const nameId = `${ids}-name-${preset}`;
                  return (
                    <button
                      aria-description={description}
                      aria-labelledby={nameId}
                      aria-pressed={preset === active}
                      className={`-mb-px ${viewLook(preset === active)} focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-page-ink`}
                      data-preset={preset}
                      id={`${ids}-toggle-${preset}`}
                      key={preset}
                      onClick={() => press(preset)}
                      onFocus={() => setStop(preset)}
                      onKeyDown={(event) => walk(event, preset)}
                      onMouseDown={(event) => event.preventDefault()}
                      ref={(node) => {
                        toggles.current[preset] = node;
                      }}
                      tabIndex={preset === tabStop ? 0 : -1}
                      type="button"
                    >
                      <span data-preset-name="" id={nameId} {...pageChrome}>
                        {PRESET_NAMES[preset]}
                      </span>
                      <ViewCount count={signal?.count} preset={preset} />
                    </button>
                  );
                })}
              </div>
              {overflow.length === 0 ? null : chooser(overflow, true)}
            </>
          )}
        </div>
      </div>
      {outline}
      {!wide && !phone ? <span className="flex-1" /> : null}
      {phone || openKeys === undefined ? null : (
        <div className={narrow ? "shrink-0" : "mb-[7px] shrink-0"}>
          <PageButton onClick={showKeys}>{CONTROL_LABELS.keys}</PageButton>
        </div>
      )}
    </div>
  );
}

function PresetChooser({
  active,
  choose,
  compact,
  options,
  trigger,
}: {
  active: Preset;
  choose: (value: string) => void;
  compact: boolean;
  options: readonly DisplayMenuOption[];
  trigger: ReactNode;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: preserve focus on the outline during a narrow chooser pointer press.
    <div
      className={compact ? "shrink-0" : "flex min-w-0 flex-1"}
      data-preset-chooser=""
      onMouseDown={compact ? undefined : keepFocusOnPress}
    >
      <DisplayMenu
        closeOnChoice
        label={compact ? MORE : CONTROL_LABELS.presets}
        onOpenChange={setOpen}
        open={open}
        openOnArrow
        sections={[
          {
            id: "view",
            onChange: choose,
            onChosenPress: compact
              ? choose
              : (value) => {
                  if (value === "conversation") choose(value);
                },
            options,
            value: active,
          },
        ]}
        trigger={trigger}
        triggerClassName={compact ? `${MORE_LOOK} ${focusVisibleRing}` : CHOOSER_LOOK}
      />
    </div>
  );
}

function ViewCount({
  count,
  preset,
}: {
  count: number | undefined;
  preset?: Preset;
}): ReactNode {
  return count === undefined ? null : (
    <span className={COUNT} data-preset-count={preset} {...authorText}>
      {count}
    </span>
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

function step(key: string, at: number, count: number): number | undefined {
  if (key === "ArrowRight") return (at + 1) % count;
  if (key === "ArrowLeft") return (at - 1 + count) % count;
  if (key === "Home") return 0;
  if (key === "End") return count - 1;
  return undefined;
}

const SIGNAL_ROOM: Readonly<Record<Filter, string>> = {
  decisions: "min-w-[14.5ch]",
  plan: "min-w-[8ch]",
  spec: "min-w-[3ch]",
  verification: "min-w-[12ch]",
};

interface DrawnSignal {
  readonly preset: Filter | "threads";
  readonly signal: PresetSignal | undefined;
}

function Signal({ preset, signal }: DrawnSignal): ReactNode {
  const room = preset === "threads" ? "" : ` ${SIGNAL_ROOM[preset]}`;
  return (
    <span
      aria-hidden={signal === undefined ? true : undefined}
      className={`inline-block${room} ${COUNT}`}
      data-preset-signal={preset}
    >
      {signal === undefined ? null : (
        <>
          <span data-preset-count={preset} {...authorText}>
            {signal.count}
          </span>
          {signal.unit === undefined ? null : (
            <span {...pageChrome}> {FILTER_SIGNAL_WORDS[signal.unit]}</span>
          )}
          {signal.flag === undefined ? null : (
            <span
              className={signal.flag.word === "failing" ? pageFailedText : pageDecisionText}
              data-preset-flag={signal.flag.word}
              {...pageChrome}
            >
              {" · "}
              <span {...authorText}>{signal.flag.count}</span>{" "}
              {FILTER_SIGNAL_WORDS[signal.flag.word]}
            </span>
          )}
        </>
      )}
    </span>
  );
}
