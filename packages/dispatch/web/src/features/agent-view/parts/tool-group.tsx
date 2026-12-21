/*
 * The tool-group element, copied from assistant-ui's `tool-group.aui.tsx` and `tool-group.tsx`
 * at commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-group.aui.tsx
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/tool-group.tsx
 * Its root, trigger and content are split here, since a run spans the turns that hold its calls
 * and each turn keeps its own element (`thread-runs.ts`): the trigger is the shared fold control,
 * drawn before the run's first member, labelled with what the run did, counted, beside its
 * statuses in words, as `tool-group.tsx` sums them, and naming every member's box as what it
 * controls; each member draws in a content box of its own, which keeps it in the page while
 * folded, hidden. A call that is no member of a run draws alone. The variants, the scroll lock
 * and the animations, which Dispatch does not draw, are dropped.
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
  useId,
  useLayoutEffect,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { textMutedOnCanvas } from "../../../theme/classes";
import { borderDefault } from "../../../theme/shell-classes";
import type { KeyedMessage } from "../dispatch-marks";
import { type MemberView, type RunMember, RunsStore, threadRuns } from "../thread-runs";

/** A thread's runs; outside a thread, a store of none, whose calls each draw alone. */
const RunsContext = createContext(new RunsStore());

const NO_BREAKS: ReadonlySet<string> = new Set();

/**
 * Holds the runs of `messages` (`threadRuns`) and the runs a person opened, for every member
 * drawn below it. A thread holds one for as long as it is mounted, so a run a person opened stays
 * open across a subagent's page opened over the thread and closed again, and across a turn
 * windowed out of the drawing and back. `breaks` names the turns a missing-turns line stands
 * before.
 */
export function RunsProvider({
  breaks = NO_BREAKS,
  children,
  messages,
}: {
  breaks?: ReadonlySet<string>;
  children: ReactNode;
  messages: readonly KeyedMessage[];
}): ReactNode {
  const prefix = useId();
  const [store] = useState(() => new RunsStore());
  const runs = useMemo(() => threadRuns(messages, breaks, prefix), [breaks, messages, prefix]);
  // The members drawn in this render read the runs it computed; those it does not draw again
  // hear of them once it commits.
  store.take(runs);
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

/** Whether the turn `key` holds only later members of a run, and so draws as part of the run's
 *  block rather than as a turn of its own. */
export function useContinuedTurn(key: string): boolean {
  const store = useContext(RunsContext);
  const continued = () => store.continued(key);
  return useSyncExternalStore(store.subscribe, continued, continued);
}

/**
 * One member of a run where `member` is one, else `children` as they are: on the run's first
 * member, the run's line, the fold control that names every member's box; then the member in its
 * box, hidden while the run is folded, which takes it out of the tab order and the accessibility
 * tree and keeps its element, and its turn's, in the page.
 */
export function RunMemberBox({
  children,
  member,
}: {
  children: ReactNode;
  member: RunMember;
}): ReactNode {
  const view = useMemberView(member);
  if (view === undefined) return children;
  return (
    <>
      {view.first ? (
        <div
          className="flex flex-wrap items-center gap-x-2"
          data-slot="tool-group"
          data-testid="agent-tool-group"
        >
          {/* The space keeps the counts apart from the control's words in the line's text, which
              the flex gap does not. */}
          <DisclosureToggle
            controls={view.controls}
            expanded={view.open}
            label={view.label}
            onToggle={view.toggle}
            testId="agent-tool-group-toggle"
          />{" "}
          <span className={`text-xs ${textMutedOnCanvas}`}>{view.counts}</span>
        </div>
      ) : null}
      <div
        className={`border-l pl-3 ${borderDefault}`}
        data-slot="tool-group-content"
        hidden={!view.open}
        id={view.boxId}
      >
        {children}
      </div>
    </>
  );
}
