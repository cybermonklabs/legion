import {
  STEP_TASK_PATTERN,
  STEP_TASK_RULE_WORDS,
} from "@legion/contracts/dispatch-tools-constants";

export interface OutlineTask {
  readonly id: string;
  readonly needs: string[];
  readonly steps: string[];
}

interface SourceTask {
  readonly task: OutlineTask;
  readonly needsByLine: Map<string, number>;
}

interface OutlineProblem {
  readonly line: number;
  readonly text: string;
}

const HEADING = /^#{1,6}(?:\s+|$)/u;
const LIST_ITEM = /^(?:[-+*]|\d+[.)])(?:\s+|$)/u;
const STEP_NAME = /^[a-z][a-z0-9-]{0,31}(?::[a-z][a-z0-9-]*)?$/u;

function nameOf(text: string): string {
  return /^`([^`]+)`$/u.exec(text)?.[1] ?? text;
}

function needsOnLine(
  source: SourceTask,
  names: string,
  line: number,
  problems: OutlineProblem[]
): void {
  for (const word of names.split(",")) {
    const need = nameOf(word.trim());
    if (!STEP_TASK_PATTERN.test(need)) {
      problems.push({
        line,
        text: `invalid dependency ${JSON.stringify(need)}. Give a short task ID.`,
      });
    } else if (source.needsByLine.has(need)) {
      problems.push({ line, text: `task ${source.task.id} needs ${need} twice` });
    } else {
      source.needsByLine.set(need, line);
      source.task.needs.push(need);
    }
  }
}

function checkNeeds(tasks: ReadonlyMap<string, SourceTask>, problems: OutlineProblem[]): void {
  const settled = new Set<string>();
  const visiting = new Set<string>();
  for (const [first, source] of tasks) {
    if (settled.has(first)) continue;
    const stack = [{ id: first, needs: source.needsByLine.entries() }];
    visiting.add(first);
    for (let frame = stack.at(-1); frame !== undefined; frame = stack.at(-1)) {
      const next = frame.needs.next();
      if (next.done === true) {
        visiting.delete(frame.id);
        settled.add(frame.id);
        stack.pop();
        continue;
      }
      const [need, line] = next.value;
      const target = tasks.get(need);
      if (target === undefined) {
        problems.push({ line, text: `task ${frame.id} needs unknown task ${need}` });
      } else if (visiting.has(need)) {
        problems.push({ line, text: `dependency ${frame.id} needs ${need} closes a cycle` });
      } else if (!settled.has(need)) {
        stack.push({ id: need, needs: target.needsByLine.entries() });
        visiting.add(need);
      }
    }
  }
}

export function parseClaimOutline(text: string): { tasks: OutlineTask[]; problems: string[] } {
  const sources = new Map<string, SourceTask>();
  const problems: OutlineProblem[] = [];
  let current: SourceTask | undefined;
  for (const [index, raw] of text
    .replace(/^\uFEFF/u, "")
    .split(/\r?\n/u)
    .entries()) {
    const line = index + 1;
    const content = raw.trim();
    if (content === "") continue;
    const top = raw === raw.trimStart();
    const heading = HEADING.test(content);
    const item = LIST_ITEM.test(content);
    if (top && (heading || item)) {
      const id = nameOf(
        heading
          ? content.replace(HEADING, "").replace(/\s+#+$/u, "")
          : content.replace(LIST_ITEM, "")
      );
      current = undefined;
      if (!STEP_TASK_PATTERN.test(id)) {
        problems.push({
          line,
          text: `invalid task ID ${JSON.stringify(id)}. Use ${STEP_TASK_RULE_WORDS}.`,
        });
      } else if (sources.has(id)) {
        problems.push({ line, text: `task ${id} is listed twice` });
      } else {
        current = { task: { id, needs: [], steps: [] }, needsByLine: new Map() };
        sources.set(id, current);
      }
      continue;
    }
    const detail = content.replace(LIST_ITEM, "");
    if (current === undefined || top) {
      problems.push({
        line,
        text: "give a task heading or list item before its indented steps and needs",
      });
    } else if (detail.startsWith("needs:")) {
      needsOnLine(current, detail.slice("needs:".length), line, problems);
    } else if (item && detail.split("+").every((word) => STEP_NAME.test(nameOf(word)))) {
      current.task.steps.push(detail.split("+").map(nameOf).join("+"));
    } else {
      problems.push({
        line,
        text: `invalid step ${JSON.stringify(detail)}. Give an indented list item with a step name.`,
      });
    }
  }
  if (sources.size === 0 && problems.length === 0)
    problems.push({ line: 1, text: "give at least one task" });
  checkNeeds(sources, problems);
  return {
    tasks: [...sources.values()].map(({ task }) => task),
    problems: problems
      .sort((a, b) => a.line - b.line)
      .map(({ line, text }) => `line ${line}: ${text}`),
  };
}
