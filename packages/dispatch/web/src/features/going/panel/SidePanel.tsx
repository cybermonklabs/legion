import { Button, IconButton, Kbd } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type CSSProperties,
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { whoAmIQuery } from "../../../api/queries";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { useFitTextarea } from "../../../hooks/useFitTextarea";
import { newSendKey } from "../../../lib/send-key";
import { bgTransparent, focusWithinBorder, textPrimaryOnSurface } from "../../../theme/classes";
import {
  borderDefault,
  borderStrong,
  card,
  dangerText,
  secondaryButtonCompact,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../../theme/shell-classes";
import { useFollowInPlace } from "../../refs/useFollowInPlace";
import { HISTORY_PATH } from "../history/history-route";
import { askOpenRun } from "../open-ask";
import { NewReply } from "../plan-card/NewReply";
import { QueuedWords } from "../plan-card/QueuedWords";
import { startChangeRun } from "../plan-card/run-api";
import { type KeptRun, keepRun } from "../plan-card/run-store";
import { loadRunView, useRunView } from "../plan-card/run-view-store";
import { usePlanBar } from "../plan-card/usePlanBar";
import { RunControls } from "../RunControls";
import { errorWords } from "../run-states";
import { usePanelCovers } from "./panel-covers";
import {
  askInPanel,
  closePanel,
  dockPanel,
  newConversation,
  type PanelState,
  type PanelTakeOver,
  panelShows,
  panelState,
  subscribePanel,
  widenPanel,
} from "./panel-store";
import { usePanelScope, useWatchPageSelection } from "./usePanelScope";

export const PANEL_ID = "going-side-panel";

const PAGE_ID = "main-content";

const ASK_PLACEHOLDER = "Ask a follow-up…";

const FIRST_PLACEHOLDER = "Ask a question, or say what to change…";

const FIRST_WORDS = "Ask a question, or say what to change.";

const START_FAILED = "Dispatch could not start the question.";

const PANEL = "z-[39] flex flex-col overflow-hidden border-l";

const SIDE = `fixed inset-0 ${PANEL} xl:static xl:z-auto xl:h-dvh xl:w-[26rem] xl:shrink-0 xl:order-3`;

const WIDE = `fixed inset-0 ${PANEL} xl:left-[var(--panel-left,0px)]`;

function usePanel() {
  const [state, setState] = useState(panelState);
  useEffect(() => subscribePanel(() => setState(panelState())), []);
  return state;
}

function headOf(taking: PanelTakeOver | undefined, title: string | undefined): string {
  if (title !== undefined && title !== "") return title;
  if (taking?.kind === "ask") return taking.words;
  return "Command bar";
}

export function SidePanel({ inset = "0px" }: { readonly inset?: string }): ReactNode {
  const state = usePanel();
  useWatchPageSelection();
  if (!state.open) return null;
  return <PanelBody inset={inset} key={state.generation} state={state} />;
}

function PanelBody({
  inset,
  state,
}: {
  readonly inset: string;
  readonly state: PanelState;
}): ReactNode {
  const scope = usePanelScope();
  const login = useQuery(whoAmIQuery()).data?.login;
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const taken = useRef<string | undefined>(undefined);
  const [failed, setFailed] = useState<string | undefined>(undefined);
  const [retry, setRetry] = useState<(() => void) | undefined>(undefined);
  const [firstDraft, setFirstDraft] = useState("");
  const follow = useFollowInPlace();
  const runView = useRunView();
  useEffect(() => {
    void loadRunView().catch(() => undefined);
  }, []);
  const changeBar = usePlanBar({
    asks: true,
    canChange: true,
    followsPage: true,
    inputRef,
    keyOrTitle: false,
    line: "search",
    login,
    onReturn: () => closePanel(),
    opens: "panel",
    place: scope.place,
    typed: "",
    words: "",
  });
  const taking = state.taking;
  const setLevel = changeBar.controls?.setLevel;
  const setMode = changeBar.controls?.setMode;
  const shownId = changeBar.turns?.id;
  const earlierKey = changeBar.turns?.earlier.join("\n") ?? "";
  const shownPlace = changeBar.place;
  useEffect(() => {
    if (shownId === undefined || login === undefined || shownPlace === undefined) return;
    panelShows({
      earlier: earlierKey === "" ? [] : earlierKey.split("\n"),
      id: shownId,
      login,
      place: shownPlace,
    });
  }, [earlierKey, login, shownId, shownPlace]);

  useEffect(() => {
    if (taking === undefined || taken.current === taking.key) return;
    if (taking.kind === "ask" && login === undefined) return;
    taken.current = taking.key;
    setFailed(undefined);
    setRetry(undefined);
    if (taking.kind === "run") {
      keepRun(taking.run);
      askOpenRun(taking.run.id, "panel");
      return;
    }
    if (login === undefined) return;
    setLevel?.(taking.level);
    setMode?.(taking.mode);
    const ask = (key: string) => {
      startChangeRun(
        {
          context: taking.place.context,
          continues: undefined,
          key,
          level: taking.level,
          line: taking.line,
          mode: taking.mode,
          words: taking.words,
        },
        login
      ).then(
        (made) => {
          const kept: KeptRun = {
            draft: "",
            id: made.id,
            login,
            place: taking.place,
            typed: taking.words,
          };
          keepRun(kept);
          askOpenRun(made.id, "panel", true);
        },
        (error: unknown) => {
          setFailed(errorWords(error, START_FAILED));
          setRetry(() => () => {
            setFailed(undefined);
            setRetry(undefined);
            ask(newSendKey());
          });
        }
      );
    };
    ask(newSendKey());
  }, [login, setLevel, setMode, taking]);

  const wide = state.width === "wide";
  const covers = usePanelCovers();
  const title = headOf(taking, changeBar.head?.first ?? changeBar.head?.title);
  const box = changeBar.box;
  const starts = box === undefined && (taking === undefined || failed !== undefined);
  const boxValue = box?.value ?? firstDraft;
  useFitTextarea(inputRef, boxValue);
  const askFirst = () => {
    const words = firstDraft.trim();
    if (words === "") return;
    setFirstDraft("");
    askInPanel({
      level: changeBar.controls?.level,
      line: "do",
      mode: changeBar.controls?.mode.sent,
      place: scope.place,
      words,
    });
  };
  const enterHint =
    box?.hint.enter === false ? (
      box.hint.words
    ) : (
      <>
        <Kbd>Enter</Kbd> {box?.hint.words ?? "to send"}
      </>
    );
  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (inputMethodKey(event)) return;
    if (changeBar.onKeyDown(event)) return;
    if (starts && event.key === "Enter" && !event.shiftKey) {
      event.preventDefault();
      if (!event.repeat) askFirst();
      return;
    }
    if (event.key === "Escape") {
      event.preventDefault();
      document.getElementById(PAGE_ID)?.focus();
    }
  };
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: only the links in the conversation act on the click.
    // biome-ignore lint/a11y/useKeyWithClickEvents: Enter on a link makes its own click.
    <aside
      aria-label="Command bar at the side"
      className={`${wide ? WIDE : SIDE} ${card} ${borderDefault}`}
      data-testid={PANEL_ID}
      data-width={state.width}
      id={PANEL_ID}
      onClick={follow}
      style={{ "--panel-left": inset } as CSSProperties}
    >
      <div
        className={`flex min-w-0 shrink-0 items-center gap-2 border-b px-3 py-2 ${borderDefault}`}
      >
        <h2
          className={`line-clamp-2 min-w-0 flex-1 break-words text-sm font-semibold ${textPrimaryOnSurface}`}
          title={title}
        >
          {title}
        </h2>
        <Link
          className={`inline-flex items-center no-underline ${secondaryButtonCompact}`}
          onClick={() => {
            if (covers) closePanel();
          }}
          to={HISTORY_PATH}
        >
          History
        </Link>
        <Button
          aria-label="New conversation"
          onClick={() => newConversation()}
          variant="secondary-compact"
        >
          New
        </Button>
        <IconButton
          icon={wide ? "dock" : "widen"}
          label={wide ? "Dock at the side" : "Widen to the whole page"}
          onClick={() => (wide ? dockPanel() : widenPanel())}
        />
        <IconButton icon="close" label="Close the panel" onClick={() => closePanel()} />
      </div>
      <div className={`flex min-h-0 w-full flex-1 flex-col ${wide ? "mx-auto max-w-3xl" : ""}`}>
        {changeBar.view === undefined || runView === undefined ? (
          <p className={`flex-1 p-3 text-sm ${textMutedOnSurface}`} role="status">
            {failed ?? (taking === undefined ? FIRST_WORDS : "Asking…")}
          </p>
        ) : (
          <div className="relative flex min-h-0 flex-1 flex-col">
            <runView.RunView {...changeBar.view} />
            <NewReply onClick={changeBar.newReply} />
          </div>
        )}
        <QueuedWords queued={changeBar.queued} />
        {failed === undefined || retry === undefined ? null : (
          <div className="flex items-center gap-2 px-3">
            <p className={`min-w-0 flex-1 text-sm ${dangerText}`} role="alert">
              {failed}
            </p>
            <Button onClick={retry} variant="secondary">
              Try again
            </Button>
          </div>
        )}
        <div className={`shrink-0 border-t p-3 ${borderDefault}`}>
          <div
            className={`flex min-w-0 items-start gap-1 rounded-lg border p-1 ${borderStrong} ${surfaceBg} ${focusWithinBorder}`}
          >
            <span className="flex min-h-[30px] shrink-0 items-center self-start">
              <span
                className={`inline-flex max-w-40 items-center truncate rounded-full px-2 text-xs font-medium ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`}
                data-testid="going-panel-chip"
              >
                {scope.chip}
              </span>
            </span>
            {/* biome-ignore lint/plugin/native-control: the panel's box runs to several lines and sits inside the bar's frame; the shared Textarea takes no such class. */}
            <textarea
              aria-label="Ask the command bar"
              className={`max-h-[calc(8lh+8px)] min-h-[30px] min-w-0 flex-1 resize-none overflow-y-auto px-2 py-1 text-sm leading-prose outline-none field-sizing-content ${bgTransparent} ${textPrimaryOnSurface}`}
              onChange={(event) =>
                box === undefined
                  ? setFirstDraft(event.target.value)
                  : box.onChange(event.target.value)
              }
              onKeyDown={onKeyDown}
              placeholder={box?.placeholder ?? (starts ? FIRST_PLACEHOLDER : ASK_PLACEHOLDER)}
              ref={inputRef}
              rows={1}
              spellCheck={false}
              value={boxValue}
            />
            {changeBar.stop === undefined ? null : (
              <span className="flex min-h-[30px] shrink-0 items-center self-start">
                <Button
                  onClick={changeBar.stop}
                  onMouseDown={(event) => event.preventDefault()}
                  variant="secondary-compact"
                >
                  Stop
                </Button>
              </span>
            )}
          </div>
          {changeBar.controls === undefined ? (
            <p className={`mt-1 min-h-4 text-right text-xs ${textMutedOnSurface}`}>{enterHint}</p>
          ) : (
            <RunControls
              controls={changeBar.controls}
              end={<span className={`text-xs ${textMutedOnSurface}`}>{enterHint}</span>}
            />
          )}
        </div>
      </div>
    </aside>
  );
}
