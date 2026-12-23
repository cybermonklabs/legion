/*
 * The tool-group element, copied from assistant-ui's `tool-group.aui.tsx` and `tool-group.tsx`
 * at commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-group.aui.tsx
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-group.tsx
 * Its root, trigger and content are apart, since a run spans the turns that hold its calls and
 * each turn keeps its own element (`thread-runs.ts`).
 *
 * Under assistant-ui's MIT License (its `LICENSE` file):
 *
 * MIT License
 *
 * Copyright (c) 2026 AgentbaseAI Inc.
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { textMutedOnCanvas } from "../../../theme/classes";
import { borderDefault, textSecondaryOnCanvas } from "../../../theme/shell-classes";
import type { KeyedMessage } from "../dispatch-marks";
import { type MemberView, type RunMember, RunsStore, threadRuns } from "../thread-runs";

const RunsContext = createContext(new RunsStore());

const NO_BREAKS: ReadonlySet<string> = new Set();

export function useRunsStore(placeTurn?: string): RunsStore {
  const [store] = useState(() => new RunsStore(placeTurn));
  return store;
}

export function RunsProvider({
  breaks = NO_BREAKS,
  children,
  messages,
  store,
}: {
  breaks?: ReadonlySet<string>;
  children: ReactNode;
  messages: readonly KeyedMessage[];
  store: RunsStore;
}): ReactNode {
  const prefix = useId();
  const runs = useMemo(() => threadRuns(messages, breaks, prefix), [breaks, messages, prefix]);
  // In render, so the members drawn in it read the runs it computed.
  store.take(runs, messages);
  useLayoutEffect(() => {
    store.publish();
  }, [runs, store]);
  return <RunsContext.Provider value={store}>{children}</RunsContext.Provider>;
}

function useMemberView(member: RunMember): MemberView | undefined {
  const store = useContext(RunsContext);
  const view = () => store.view(member);
  return useSyncExternalStore(store.subscribe, view, view);
}

export function useContinuedTurn(key: string): boolean {
  const store = useContext(RunsContext);
  const continued = () => store.continued(key);
  return useSyncExternalStore(store.subscribe, continued, continued);
}

export function useHeldRuns(): RunsStore {
  return useContext(RunsContext);
}

export const HELD_RUN_LINE = { className: "flex min-h-11 items-center", down: 44 } as const;

export function RunMemberBox({
  children,
  held = false,
  member,
}: {
  children: ReactNode;
  held?: boolean;
  member: RunMember;
}): ReactNode {
  const store = useContext(RunsContext);
  const view = useMemberView(member);
  const box = useRef<HTMLDivElement>(null);
  const folded = view?.open === false;
  // React writes `hidden` only as a flag, so the `until-found` state is set on the element.
  useLayoutEffect(() => {
    if (folded) box.current?.setAttribute("hidden", "until-found");
    else box.current?.removeAttribute("hidden");
  }, [folded]);
  useEffect(() => {
    const node = box.current;
    if (node === null) return;
    const found = () => store.open(member);
    node.addEventListener("beforematch", found);
    return () => node.removeEventListener("beforematch", found);
  }, [member, store]);
  return (
    <>
      {view?.first === true ? (
        <div
          className="flex flex-wrap items-center gap-x-2"
          data-slot="tool-group"
          data-testid="agent-tool-group"
        >
          {/* The space keeps the counts apart from the control's words in the line's text, which
              the flex gap does not. */}
          {held ? (
            <span
              className={`${HELD_RUN_LINE.className} text-sm font-medium ${textSecondaryOnCanvas}`}
            >
              {view.label}
            </span>
          ) : (
            <DisclosureToggle
              controls={view.controls}
              expanded={view.open}
              label={view.label}
              onToggle={view.toggle}
              testId="agent-tool-group-toggle"
            />
          )}{" "}
          <span className={`text-xs ${textMutedOnCanvas}`}>{view.counts}</span>
        </div>
      ) : null}
      <div
        className={view === undefined ? undefined : `border-l pl-3 ${borderDefault}`}
        data-slot={view === undefined ? undefined : "tool-group-content"}
        id={view?.boxId}
        onClickCapture={(press) => {
          const shut =
            press.target instanceof Element
              ? press.target.closest('[aria-expanded="false"]')
              : null;
          if (shut !== null && press.currentTarget.contains(shut)) store.open(member);
        }}
        ref={box}
      >
        {children}
      </div>
    </>
  );
}
