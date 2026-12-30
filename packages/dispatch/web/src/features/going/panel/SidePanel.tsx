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
import { newSendKey } from "../../../lib/send-key";
import { bgTransparent, focusWithinBorder, textPrimaryOnSurface } from "../../../theme/classes";
import {
  borderDefault,
  borderStrong,
  card,
  dangerText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
} from "../../../theme/shell-classes";
import { useFollowInPlace } from "../../refs/useFollowInPlace";
import {
  dropTiming,
  type PressTiming,
  passOf,
  passTiming,
  pressTiming,
  type TimingPass,
} from "../plan-card/RunTiming";
import { startChangeRun } from "../plan-card/run-api";
import { type KeptRun, keepRun } from "../plan-card/run-store";
import { usePlanBar } from "../plan-card/usePlanBar";
import { errorWords } from "../plan-card/useRun";
import {
  closePanel,
  dockPanel,
  newConversation,
  type PanelState,
  type PanelTakeOver,
  panelState,
  subscribePanel,
  widenPanel,
} from "./panel-store";
import { usePanelScope } from "./usePanelScope";

export const PANEL_ID = "going-side-panel";

const PAGE_ID = "main-content";

const HISTORY_PATH = "/command-bar";

const ASK_PLACEHOLDER = "Ask a follow-up…";

const START_FAILED = "Dispatch could not start the question.";

const PANEL = "z-40 flex flex-col overflow-hidden border-l";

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

export function usePanelCovers(): boolean {
  const state = usePanel();
  return state.open && state.width === "wide";
}

export function SidePanel({ inset = "0px" }: { readonly inset?: string }): ReactNode {
  const state = usePanel();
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
  const [wanted, setWanted] = useState<string | undefined>(undefined);
  const [failed, setFailed] = useState<string | undefined>(undefined);
  const [retry, setRetry] = useState<(() => void) | undefined>(undefined);
  const follow = useFollowInPlace();
  const changeBar = usePlanBar({
    asks: true,
    canChange: true,
    context: scope.context,
    followsPage: true,
    inputRef,
    keyOrTitle: false,
    line: "search",
    login,
    onReturn: () => closePanel(),
    typed: "",
    words: "",
  });
  const lines = changeBar.kept?.lines;
  const taking = state.taking;

  useEffect(() => {
    if (taking === undefined || taken.current === taking.key) return;
    taken.current = taking.key;
    setFailed(undefined);
    setRetry(undefined);
    const wanted = () => panelState().taking?.key === taking.key;
    if (taking.kind === "run") {
      const { id } = taking.run;
      const pass = passOf(id);
      // Closing the panel, or another request in it, ends the press passed with a run it has not
      // opened. A run it opened took that hand-over already, so the drop does nothing then.
      const stop = subscribePanel(() => {
        if (wanted()) return;
        stop();
        if (pass !== undefined) dropTiming(id, pass);
      });
      keepRun(taking.run);
      setWanted(id);
      return;
    }
    if (login === undefined) return;
    const ask = (key: string, press: PressTiming) => {
      let passed: { readonly id: string; readonly pass: TimingPass } | undefined;
      // Closing the panel, or another request in it, ends the press of a run it has not opened.
      const stop = subscribePanel(() => {
        if (wanted()) return;
        stop();
        if (passed === undefined) press.end("abandoned");
        else dropTiming(passed.id, passed.pass);
      });
      startChangeRun(
        {
          context: taking.context,
          continues: undefined,
          key,
          line: taking.line,
          words: taking.words,
        },
        login
      ).then(
        (made) => {
          if (wanted()) passed = { id: made.id, pass: passTiming(made.id, press) };
          const kept: KeptRun = {
            context: taking.context,
            draft: "",
            id: made.id,
            login,
            turns: [taking.words],
            typed: taking.words,
          };
          keepRun(kept);
          setWanted(made.id);
        },
        (error: unknown) => {
          press.end("failed");
          setFailed(errorWords(error, START_FAILED));
          setRetry(() => () => {
            setFailed(undefined);
            setRetry(undefined);
            ask(newSendKey(), pressTiming(taking.line, performance.now()));
          });
        }
      );
    };
    ask(newSendKey(), pressTiming(taking.line, taking.pressedAt));
  }, [login, taking]);

  useEffect(() => {
    if (wanted === undefined) return;
    const line = lines?.find((one) => one.id === wanted);
    if (line === undefined) return;
    setWanted(undefined);
    line.onOpen();
  }, [lines, wanted]);

  const wide = state.width === "wide";
  const title = headOf(taking, changeBar.head?.title);
  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (inputMethodKey(event)) return;
    if (changeBar.onKeyDown(event)) return;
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
        <h2 className={`min-w-0 flex-1 truncate text-sm font-semibold ${textPrimaryOnSurface}`}>
          {title}
        </h2>
        <Link
          className={`shrink-0 rounded-md px-2 py-1 text-xs font-medium no-underline ${textMutedOnSurface}`}
          to={HISTORY_PATH}
        >
          History
        </Link>
        <Button onClick={() => newConversation()} variant="secondary-compact">
          New conversation
        </Button>
        <IconButton
          icon={wide ? "dock" : "widen"}
          label={wide ? "Dock at the side" : "Widen to the whole page"}
          onClick={() => (wide ? dockPanel() : widenPanel())}
        />
        <IconButton icon="close" label="Close the panel" onClick={() => closePanel()} />
      </div>
      <div className={`flex min-h-0 w-full flex-1 flex-col ${wide ? "mx-auto max-w-5xl" : ""}`}>
        {changeBar.view ?? (
          <p className={`flex-1 p-3 text-sm ${textMutedOnSurface}`} role="status">
            {failed === undefined ? "Asking…" : failed}
          </p>
        )}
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
                className={`inline-flex max-w-40 items-center truncate rounded-full px-2 text-xs font-medium ${surfaceMutedBg} ${textMutedOnSurface}`}
                data-testid="going-panel-chip"
              >
                {scope.chip}
              </span>
            </span>
            {/* biome-ignore lint/plugin/native-control: the panel's box runs to several lines and sits inside the bar's frame; the shared Textarea takes no such class. */}
            <textarea
              aria-label="Ask the command bar"
              className={`max-h-[calc(8lh+8px)] min-h-[30px] min-w-0 flex-1 resize-none overflow-y-auto px-2 py-1 text-sm leading-prose outline-none field-sizing-content ${bgTransparent} ${textPrimaryOnSurface}`}
              onChange={(event) => changeBar.box?.onChange(event.target.value)}
              onKeyDown={onKeyDown}
              placeholder={changeBar.box?.placeholder ?? ASK_PLACEHOLDER}
              ref={inputRef}
              rows={1}
              spellCheck={false}
              value={changeBar.box?.value ?? ""}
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
          <p className={`mt-1 text-right text-xs ${textMutedOnSurface}`}>
            <Kbd>Enter</Kbd> to send
          </p>
        </div>
      </div>
    </aside>
  );
}
