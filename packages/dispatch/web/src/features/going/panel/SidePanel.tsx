import { Button, COMPACT_SECONDARY, IconButton } from "@legion/design/ui";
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
import { textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault, card, textMutedOnSurface } from "../../../theme/shell-classes";
import { useFollowInPlace } from "../../refs/useFollowInPlace";
import { BarBox, BoxFoot } from "../../search/BarBox";
import { usePanelScope, useWatchPageSelection } from "../../search/usePanelScope";
import { keepPanelBox, keptPanelBox } from "../../writes/going-drafts";
import { HISTORY_PATH, HISTORY_TITLE } from "../history/history-route";
import { askOpenRun, panelHandsBack } from "../open-ask";
import { NewReply } from "../plan-card/NewReply";
import { QueuedWords } from "../plan-card/QueuedWords";
import { keepRun } from "../plan-card/run-store";
import { loadRunView, useRunView } from "../plan-card/run-view-store";
import { type BarHint, usePlanBar } from "../plan-card/usePlanBar";
import { PANEL_AT_SIDE, usePanelCovers } from "./panel-covers";
import {
  askInPanel,
  closePanel,
  dockPanel,
  keepPanelAsk,
  newConversation,
  type PanelState,
  type PanelTakeOver,
  panelAskEnded,
  panelAskStopped,
  panelShows,
  panelState,
  subscribePanel,
  widenPanel,
} from "./panel-store";

export const PANEL_ID = "going-side-panel";

const PAGE_ID = "main-content";

const ASK_PLACEHOLDER = "Ask a follow-up…";

const SEND_HINT: BarHint = { enter: true, words: "to send" };

const FIRST_PLACEHOLDER = "Ask a question, or say what to change…";

const FIRST_WORDS = "Ask a question, or say what to change.";

const PANEL = "z-[39] flex flex-col overflow-hidden border-l";

const SIDE = `${PANEL} ${PANEL_AT_SIDE}`;

const WIDE = `fixed inset-0 ${PANEL} xl:left-[var(--panel-left,0px)]`;

function usePanel() {
  const [state, setState] = useState(panelState);
  useEffect(() => subscribePanel(() => setState(panelState())), []);
  return state;
}

function headOf(taking: PanelTakeOver | undefined, title: string | undefined): string {
  if (title !== undefined) return title;
  if (taking?.kind === "ask") return taking.words;
  return HISTORY_TITLE;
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
  const [firstDraft, setFirstDraft] = useState(() => state.draft ?? keptPanelBox(login, undefined));
  const follow = useFollowInPlace();
  const panel = useRef<HTMLElement>(null);
  useEffect(() => {
    const aside = panel.current;
    if (aside === null) return;
    aside.addEventListener("click", follow);
    return () => aside.removeEventListener("click", follow);
  }, [follow]);
  const runView = useRunView();
  useEffect(() => {
    void loadRunView().catch(() => undefined);
  }, []);
  const changeBar = usePlanBar({
    asks: true,
    canChange: true,
    dropChip: scope.drop,
    followsPage: true,
    inputRef,
    keepAsk: keepPanelAsk,
    keyOrTitle: false,
    line: "search",
    login,
    onReturn: () => closePanel(),
    opens: "panel",
    place: scope.place,
    typed: "",
    words: "",
  });
  const handOff = useRef(changeBar.handOff);
  handOff.current = changeBar.handOff;
  useEffect(() => {
    panelHandsBack(() => {
      const run = panelState().open ? handOff.current?.() : undefined;
      if (run === undefined) return undefined;
      keepRun(run);
      closePanel();
      return run.id;
    });
    return () => panelHandsBack(undefined);
  }, []);
  const taking = state.taking;
  const setLevel = changeBar.controls?.setLevel;
  const setMode = changeBar.controls?.setMode;
  const askInBar = changeBar.ask;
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
  const asking = changeBar.asking;
  const askingWas = useRef<string | undefined>(undefined);
  useEffect(() => {
    const was = askingWas.current;
    askingWas.current = asking;
    if (was !== undefined && was !== asking) panelAskEnded(was);
  }, [asking]);
  const askStopped = changeBar.askStopped;
  useEffect(() => {
    if (asking !== undefined && askStopped) panelAskStopped(asking);
  }, [asking, askStopped]);

  useEffect(() => {
    if (taking === undefined || taken.current === taking.key) return;
    if (taking.kind === "ask" && login === undefined) return;
    taken.current = taking.key;
    if (taking.kind === "run") {
      const { draft, id } = taking.run;
      keepRun(draft?.trim() ? taking.run : { ...taking.run, draft: keptPanelBox(login, id) });
      askOpenRun(taking.run.id, "panel");
      return;
    }
    if (login === undefined) return;
    setLevel?.(taking.level);
    setMode?.(taking.mode);
    askInBar({
      again: taking.again,
      continues: taking.continues,
      earlier: taking.earlier,
      key: taking.key,
      level: taking.level,
      line: taking.line,
      mode: taking.mode,
      place: taking.place,
      stop: taking.stop,
      words: taking.words,
    });
  }, [askInBar, login, setLevel, setMode, taking]);

  const wide = state.width === "wide";
  const covers = usePanelCovers();
  const title = headOf(taking, changeBar.head?.title);
  const box = changeBar.box;
  const starts = box === undefined && taking === undefined;
  const boxValue = box?.value ?? firstDraft;
  useEffect(() => {
    keepPanelBox(login, shownId, boxValue);
  }, [boxValue, login, shownId]);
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
    <aside
      aria-label="Command bar at the side"
      className={`${wide ? WIDE : SIDE} ${card} ${borderDefault}`}
      data-testid={PANEL_ID}
      data-width={state.width}
      id={PANEL_ID}
      ref={panel}
      style={{ "--panel-left": inset } as CSSProperties}
    >
      <div
        className={`flex min-w-0 shrink-0 items-center gap-2 border-b px-3 py-2 ${borderDefault}`}
      >
        <h2
          className={`min-w-0 flex-1 truncate text-sm font-semibold ${textPrimaryOnSurface}`}
          title={title}
        >
          {title}
        </h2>
        <Link
          className={`inline-flex items-center no-underline ${COMPACT_SECONDARY}`}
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
        <IconButton
          icon="close"
          label="Close the panel"
          onClick={() => {
            closePanel();
            document.getElementById(PAGE_ID)?.focus();
          }}
        />
      </div>
      <div className={`flex min-h-0 w-full flex-1 flex-col ${wide ? "mx-auto max-w-3xl" : ""}`}>
        {changeBar.view === undefined || runView === undefined ? (
          <p className={`flex-1 p-3 text-sm ${textMutedOnSurface}`} role="status">
            {taking === undefined ? FIRST_WORDS : "Asking…"}
          </p>
        ) : (
          <div className="relative flex min-h-0 flex-1 flex-col">
            <runView.RunView {...changeBar.view} />
            <NewReply reply={changeBar.newReply} />
          </div>
        )}
        <QueuedWords queued={changeBar.queued} />
        <div className={`shrink-0 border-t p-3 ${borderDefault}`}>
          <BarBox
            inputRef={inputRef}
            label="Ask the command bar"
            onChange={box === undefined ? setFirstDraft : box.onChange}
            onKeyDown={onKeyDown}
            onStop={changeBar.stop}
            placeholder={box?.placeholder ?? (starts ? FIRST_PLACEHOLDER : ASK_PLACEHOLDER)}
            scope={
              scope.place.scope === undefined
                ? undefined
                : { scope: scope.place.scope, widen: undefined }
            }
            value={boxValue}
          />
          <BoxFoot controls={changeBar.controls} hint={box?.hint ?? SEND_HINT} />
        </div>
      </div>
    </aside>
  );
}
