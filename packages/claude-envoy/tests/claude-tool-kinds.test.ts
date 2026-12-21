/**
 * Claude Code's tool names on the table of kinds (`../src/claude-tool-kinds`), for the argument
 * shapes of Claude Code's built-in tools a recorded session cannot reach all of
 * (`./agent-stream-claude-records.test.ts` reads the recorded ones), and the to-do list's fold
 * (`../src/claude-task-list`). Every view is read back through the contract's own readers, as the
 * publisher reads it, so a view the viewer would drop fails here.
 */
import { expect, test } from "bun:test"
import {
  AGENT_STREAM_TOOL_LIMITS,
  readAgentStreamToolCallView,
  readAgentStreamToolResultView,
} from "@legion/contracts"
import { ClaudeTaskList } from "../src/claude-task-list"
import { claudeCallFields, claudeResultView } from "../src/claude-tool-kinds"

function described(name: string, args: unknown) {
  const fields = claudeCallFields(name, args)
  expect(readAgentStreamToolCallView(fields.view)).toEqual(fields.view)
  return fields
}

test("an edit's arguments give its file and the hunk of each replacement", () => {
  expect(
    described("Edit", {
      file_path: "/work/app.ts",
      new_string: "const a = 1\nconst b = 3\nreturn a",
      old_string: "const a = 1\nconst b = 2\nreturn a",
    }),
  ).toEqual({
    kind: "edit",
    title: "/work/app.ts",
    view: {
      diff: {
        files: [
          {
            hunks: [
              {
                lines: [
                  { kind: "context", text: "const a = 1" },
                  { kind: "removed", text: "const b = 2" },
                  { kind: "added", text: "const b = 3" },
                  { kind: "context", text: "return a" },
                ],
                newStart: 1,
                oldStart: 1,
              },
            ],
            path: "/work/app.ts",
          },
        ],
      },
      kind: "edit",
      path: "/work/app.ts",
    },
  })
  const multi = described("MultiEdit", {
    edits: [
      { new_string: "x", old_string: "y" },
      { new_string: "", old_string: "gone" },
    ],
    file_path: "/work/b.ts",
  })
  expect(multi.view).toMatchObject({
    diff: {
      files: [
        {
          hunks: [
            {
              lines: [
                { kind: "removed", text: "y" },
                { kind: "added", text: "x" },
              ],
            },
            { lines: [{ kind: "removed", text: "gone" }] },
          ],
        },
      ],
    },
  })
  // A file written whole, or a notebook cell, names its file and no replacement.
  expect(described("Write", { content: "all", file_path: "/work/new.ts" })).toEqual({
    kind: "edit",
    title: "/work/new.ts",
    view: { kind: "edit", path: "/work/new.ts" },
  })
  expect(
    described("NotebookEdit", { new_source: "1", notebook_path: "/work/n.ipynb" }).view,
  ).toEqual({ kind: "edit", path: "/work/n.ipynb" })
})

test("an edit past the diff's caps keeps its first lines and counts the rest", () => {
  const old = Array.from(
    { length: AGENT_STREAM_TOOL_LIMITS.diffLines },
    (_, index) => `old ${index}`,
  )
  const fields = described("Edit", {
    file_path: "/work/big.ts",
    new_string: "new",
    old_string: old.join("\n"),
  })
  expect(fields.view).toMatchObject({ diff: { omitted: 1 } })
})

test("a command, a search, a fetch and a question each take their view and title", () => {
  expect(described("Bash", { command: "date", description: "Print today's date" })).toEqual({
    kind: "execute",
    title: "Print today's date",
    view: { command: "date", kind: "execute" },
  })
  expect(described("Bash", { command: "ls -la\npwd" }).title).toBe("ls -la")
  expect(described("Grep", { path: "src", pattern: "TODO" })).toEqual({
    kind: "search",
    title: "TODO",
    view: { kind: "search", path: "src", query: "TODO" },
  })
  expect(described("Glob", { pattern: "**/*.ts" }).view).toEqual({
    kind: "search",
    query: "**/*.ts",
  })
  expect(described("WebFetch", { prompt: "summarize", url: "https://example.com/a" })).toEqual({
    kind: "fetch",
    title: "https://example.com/a",
    view: { kind: "fetch", url: "https://example.com/a" },
  })
  expect(described("WebSearch", { query: "bun test filters" }).view).toEqual({
    kind: "fetch",
    url: "bun test filters",
  })
  expect(
    described("AskUserQuestion", {
      questions: [
        {
          header: "Color",
          multiSelect: false,
          options: [
            { description: "warm", label: "Red" },
            { description: "cool", label: "Blue" },
          ],
          question: "Which color?",
        },
      ],
    }),
  ).toEqual({
    kind: "question",
    title: "Which color?",
    view: {
      kind: "question",
      question: { choices: ["Red", "Blue"], multiple: false, question: "Which color?" },
    },
  })
  expect(described("ToolSearch", { query: "select:TaskCreate" })).toEqual({ kind: "other" })
  expect(described("mcp__server__tool", { anything: 1 })).toEqual({ kind: "other" })
})

test("a call whose arguments are still streaming takes its kind alone", () => {
  expect(claudeCallFields("Bash", '{"command": "da')).toEqual({ kind: "execute" })
})

// The form asks each of its questions: the first is the view's question, which an older viewer
// draws alone, and the later ones follow in order. Each list past its cap keeps its first items and
// counts the rest.
test("a question call sends every question of its form, and counts the choices and questions past their caps", () => {
  const { questionChoices, questions } = AGENT_STREAM_TOOL_LIMITS
  const asked = (index: number, choices = 2) => ({
    multiSelect: index % 2 === 1,
    options: Array.from({ length: choices }, (_, choice) => ({ label: `Choice ${choice}` })),
    question: `Question ${index}?`,
  })
  const labels = (count: number) => Array.from({ length: count }, (_, choice) => `Choice ${choice}`)

  expect(described("AskUserQuestion", { questions: [asked(0), asked(1, 3)] })).toEqual({
    kind: "question",
    title: "Question 0?",
    view: {
      kind: "question",
      more: [{ choices: labels(3), multiple: true, question: "Question 1?" }],
      question: { choices: labels(2), multiple: false, question: "Question 0?" },
    },
  })

  const crowded = described("AskUserQuestion", {
    questions: Array.from({ length: questions + 2 }, (_, index) =>
      asked(index, index === 0 ? questionChoices + 3 : 2),
    ),
  }).view
  expect(crowded).toMatchObject({
    kind: "question",
    omitted: 2,
    question: { choices: labels(questionChoices), omitted: 3, question: "Question 0?" },
  })
  expect(crowded?.kind === "question" ? crowded.more?.map(({ question }) => question) : []).toEqual(
    Array.from({ length: questions - 1 }, (_, index) => `Question ${index + 1}?`),
  )
})

test("TodoWrite's arguments hold the whole list, and a subagent call names its task", () => {
  expect(
    described("TodoWrite", {
      todos: [
        { activeForm: "Reading", content: "Read", status: "completed" },
        { activeForm: "Writing", content: "Write", status: "in_progress" },
        { content: "Unknown", status: "someday" },
      ],
    }).view,
  ).toEqual({
    kind: "plan",
    plan: {
      entries: [
        { activeForm: "Reading", content: "Read", status: "completed" },
        { activeForm: "Writing", content: "Write", status: "in_progress" },
      ],
    },
  })
  expect(
    described("Task", { description: "Review", prompt: "look", subagent_type: "reviewer" }),
  ).toEqual({
    kind: "subagent",
    title: "Review",
    view: { kind: "subagent", tasks: [{ agent: "reviewer", title: "Review" }] },
  })
})

test("an edit's result gives the hunks Claude Code applied, and a subagent's its child", () => {
  const view = claudeResultView("Edit", {
    filePath: "/work/app.ts",
    originalFile: "const a = 1\nconst b = 2\n",
    structuredPatch: [
      {
        lines: [" const a = 1", "-const b = 2", "+const b = 3", "\\ No newline at end of file"],
        newLines: 2,
        newStart: 4,
        oldLines: 2,
        oldStart: 4,
      },
    ],
  })
  expect(readAgentStreamToolResultView(view)).toEqual(view)
  expect(view).toEqual({
    diff: {
      files: [
        {
          hunks: [
            {
              lines: [
                { kind: "context", text: "const a = 1" },
                { kind: "removed", text: "const b = 2" },
                { kind: "added", text: "const b = 3" },
              ],
              newStart: 4,
              oldStart: 4,
            },
          ],
          path: "/work/app.ts",
        },
      ],
    },
    kind: "edit",
  })
  expect(claudeResultView("Agent", { agentId: "a1b2", status: "completed" })).toEqual({
    children: ["a1b2"],
    kind: "subagent",
  })
  expect(claudeResultView("Bash", { stderr: "", stdout: "ok" })).toBeUndefined()
})

test("the list folds creates and updates by their time, drops a deleted task, and TodoWrite replaces it", () => {
  const list = new ClaudeTaskList()
  list.add(10, "create-1", { activeForm: "Reading", content: "Read", id: "1", kind: "create" })
  list.add(30, "update-1", {
    activeForm: undefined,
    content: undefined,
    id: "1",
    kind: "update",
    status: "completed",
  })
  // A subagent's create, read after the update that came later.
  list.add(20, "create-2", { activeForm: undefined, content: "Check", id: "2", kind: "create" })
  expect(list.latest()).toEqual({
    plan: {
      entries: [
        { activeForm: "Reading", content: "Read", id: "1", status: "completed" },
        { content: "Check", id: "2", status: "pending" },
      ],
    },
    toolCallId: "update-1",
  })
  expect(list.update("create-2")?.plan.entries.map(({ id, status }) => [id, status])).toEqual([
    ["1", "pending"],
    ["2", "pending"],
  ])
  list.add(40, "delete-2", {
    activeForm: undefined,
    content: undefined,
    id: "2",
    kind: "update",
    status: "deleted",
  })
  expect(list.latest().plan.entries.map(({ id }) => id)).toEqual(["1"])
  list.add(50, "todo", { entries: [{ content: "Only", status: "pending" }], kind: "replace" })
  expect(list.latest().plan).toEqual({ entries: [{ content: "Only", status: "pending" }] })
  expect(list.written).toBe(true)
})
