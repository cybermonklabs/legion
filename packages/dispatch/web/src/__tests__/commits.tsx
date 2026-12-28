import { notifyManager } from "@tanstack/react-query";
import { act } from "@testing-library/react";
import { Profiler, type ReactNode } from "react";

export interface Commit<Host> {
  readonly drawn: string;
  readonly host: Host;
}

export interface Commits<Host> {
  readonly Recorded: (props: { children: ReactNode; host: Host }) => ReactNode;
  readonly markAt: (target: EventTarget, type: string) => () => readonly Commit<Host>[];
}

export function recordCommits<Host>(draw: () => string): Commits<Host> {
  const commits: Commit<Host>[] = [];
  return {
    Recorded: ({ children, host }) => (
      <Profiler id="recorded" onRender={() => commits.push({ drawn: draw(), host })}>
        {children}
      </Profiler>
    ),
    markAt: (target, type) => {
      let mark: number | undefined;
      target.addEventListener(
        type,
        () => {
          mark = commits.length;
        },
        { capture: true, once: true }
      );
      return () => {
        if (mark === undefined) throw new Error(`no ${type} event has marked the commits yet`);
        return commits.slice(mark);
      };
    },
  };
}

export function drawnPick(trigger: HTMLElement): string {
  const [, ...shown] = trigger.getAttribute("aria-labelledby")?.split(" ") ?? [];
  const named = shown.map((id) => document.getElementById(id)?.textContent).join(" ");
  return `${named} ${trigger.textContent}`;
}

export interface HeldNotifications {
  readonly held: () => number;
  readonly tell: () => void;
}

export function holdNotifications(): HeldNotifications {
  const untold: (() => void)[] = [];
  notifyManager.setScheduler((tell) => {
    untold.push(tell);
  });
  return {
    held: () => untold.length,
    tell: () => {
      notifyManager.setScheduler((tell) => tell());
      for (const tell of untold.splice(0)) act(() => tell());
    },
  };
}
