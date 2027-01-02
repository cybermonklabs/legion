import type { TimelineTask } from "@legion/contracts/dispatch-api-v2";
import { type ReactNode, useCallback, useLayoutEffect, useState } from "react";
import { plainHeadlineText } from "../../refs/markdown-engine";
import { usePlainHeadline } from "../../refs/plain-text";
import { EMPTY_CUT } from "../../refs/task-comments";
import { LEADING_LABEL } from "../first-line";
import { TIMELINE_WORDS } from "./timeline-words";

export interface TaskName {
  readonly line: string;
  readonly name: string;
}

type NoteName = (key: string, name: TaskName | undefined) => void;

const SENTENCE_END = /[.!?](?=\s+["'“‘(]?[\p{Lu}\d])/gu;
const TASK_NUMBER = /^task\s+\d+[.:]?$/i;

function isLabel(sentence: string): boolean {
  const words = sentence.trim();
  return TASK_NUMBER.test(words) || LEADING_LABEL.exec(words)?.[0] === words;
}

export function firstSentence(line: string): string {
  for (const end of line.matchAll(SENTENCE_END)) {
    const sentence = line.slice(0, end.index + 1);
    if (!isLabel(sentence)) return sentence;
  }
  return line;
}

function TaskNameRead({
  issue,
  label,
  noteName,
  task,
}: {
  issue: string;
  label: string;
  noteName: NoteName;
  task: string;
}): ReactNode {
  const { reads, text } = usePlainHeadline(undefined, label, {
    firstLine: true,
    issue,
    taskComments: EMPTY_CUT,
  });
  const words = text === undefined ? undefined : plainHeadlineText(text)?.trim();
  const line = words === "" ? TIMELINE_WORDS.task : words;
  const name = line === undefined ? undefined : firstSentence(line);
  useLayoutEffect(() => {
    noteName(task, line === undefined || name === undefined ? undefined : { line, name });
  }, [line, name, noteName, task]);
  useLayoutEffect(() => () => noteName(task, undefined), [noteName, task]);
  return reads;
}

export function useTaskNames(): {
  readonly names: ReadonlyMap<string, TaskName>;
  readonly noteName: NoteName;
} {
  const [names, setNames] = useState<ReadonlyMap<string, TaskName>>(() => new Map());
  const noteName = useCallback<NoteName>((key, name) => {
    setNames((held) => {
      const had = held.get(key);
      if (had?.line === name?.line && had?.name === name?.name) return held;
      const next = new Map(held);
      if (name === undefined) next.delete(key);
      else next.set(key, name);
      return next;
    });
  }, []);
  return { names, noteName };
}

export function TaskNameReads({
  issue,
  noteName,
  tasks,
}: {
  issue: string;
  noteName: NoteName;
  tasks: readonly TimelineTask[];
}): ReactNode {
  return tasks.map((task) => (
    <TaskNameRead
      issue={task.issue_key ?? issue}
      key={task.key}
      label={task.label}
      noteName={noteName}
      task={task.key}
    />
  ));
}
