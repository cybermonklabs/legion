import { expect, test } from "bun:test"
import pane from "../../contracts/fixtures/launcher/claude-pane-argv.json"
import { addsOnlyItsOwnWords, forkedConversation, opensNoConversation } from "../src/claude-launch"

const ID = "af5e1839-1f85-4729-a9bb-0c9c30d83786"

test.each<[string, readonly string[], boolean, boolean]>([
  ["no option", [], true, true],
  ["a prompt", ["fix the build"], true, true],
  ["a harmless option", ["--verbose", "go on"], true, true],
  ["an option with its value", ["--model", "opus", "--settings=/work/settings.json"], true, true],
  ["joined short options", ["-pd", "go on"], true, true],
  ["a value joined to a short option", ["-nreview"], true, true],
  ["a release's new option", ["--carry-over"], false, false],
  ["a new short option", ["-pz"], false, false],
  ["a value given to an option that takes none", ["--verbose=1"], false, false],
  ["a prompt with a word that begins with a dash", ["why does --resume fail"], true, false],
  ["a prompt with a dash", ["fix it - now"], true, false],
  ["a value that begins with a dash", ["--append-system-prompt", "--resume"], true, false],
  ["a prompt after --", ["-p", "--", "--resume"], true, false],
  ["--resume id", ["--resume", ID], false, false],
  ["--resume=id", [`--resume=${ID}`], false, false],
  ["-r id", ["-r", ID], false, false],
  ["-rid", [`-r${ID}`], false, false],
  ["-pc", ["-pc"], false, false],
  ["-pr id", ["-pr", ID], false, false],
  ["--continue", ["--continue"], false, false],
  ["--from-pr", ["--from-pr", "7"], false, false],
  ["--teleport", ["--teleport"], false, false],
  ["messages of its client", ["-p", "--input-format", "stream-json"], false, false],
])(
  "a start with %s opens no conversation only where its words show it",
  (_start, words, argv, line) => {
    expect(opensNoConversation({ argv: ["claude", ...words] })).toBe(argv)
    expect(opensNoConversation({ line: ["claude", ...words].join(" ") })).toBe(line)
  },
)

test("a Legion pane's own start opens no conversation, and the same options elsewhere can", () => {
  expect(opensNoConversation({ argv: pane }, true)).toBe(true)
  expect(opensNoConversation({ argv: pane })).toBe(false)
  const resumed = pane.map((word) => (word === "--session-id" ? "--resume" : word))
  expect(opensNoConversation({ argv: resumed }, true)).toBe(false)
  expect(addsOnlyItsOwnWords({ argv: resumed }, true)).toBe(true)
  expect(addsOnlyItsOwnWords({ argv: resumed })).toBe(false)
})

test("arguments that nobody could read, or that could be cut off, prove nothing", () => {
  expect(opensNoConversation(undefined)).toBe(false)
  expect(opensNoConversation({ argv: [""] })).toBe(false)
  expect(opensNoConversation({ line: "" })).toBe(false)
  const line = "claude ".padEnd(4_095, "x")
  expect(opensNoConversation({ line })).toBe(false)
  expect(opensNoConversation({ line: line.slice(1) })).toBe(true)
})

test.each<[string, readonly string[], string | undefined]>([
  ["--resume id", ["--resume", ID, "--fork-session"], ID],
  ["--resume=id", ["--fork-session", `--resume=${ID}`], ID],
  ["-r id", ["-r", ID, "--fork-session"], ID],
  ["-rid", [`-pr${ID}`, "--fork-session", "go on"], ID],
  ["no --fork-session", ["--resume", ID], undefined],
  ["no session", ["--resume", "--fork-session"], undefined],
  ["two sessions", ["--resume", ID, "-r", ID, "--fork-session"], undefined],
  ["--continue beside it", ["-c", "--resume", ID, "--fork-session"], undefined],
  ["an option that nobody knows", ["--carry-over", "--resume", ID, "--fork-session"], undefined],
  ["its session in the prompt", ["--continue", "--fork-session", `--resume ${ID}`], undefined],
  ["its session in a value", ["--fork-session", "--system-prompt", "-r", ID], undefined],
])(
  "a fork launched with %s names a session only where that is what it copies",
  (_form, words, named) => {
    expect(forkedConversation({ argv: ["claude", ...words] })).toBe(named)
    expect(forkedConversation({ line: ["claude", ...words].join(" ") })).toBeUndefined()
  },
)

test.each<[string, readonly string[], { argv: boolean; line: boolean }]>([
  ["a session's id", ["--resume", ID], { argv: true, line: true }],
  ["the last session", ["-c"], { argv: true, line: true }],
  ["a transcript file", ["--resume", "/work/copy.jsonl"], { argv: false, line: false }],
  ["a transcript file, joined", ["--resume=/work/copy.jsonl"], { argv: false, line: false }],
  [
    "a transcript file that it forks",
    ["--fork-session", "-r", "/work/copy.jsonl"],
    { argv: true, line: false },
  ],
  [
    "a transcript file and a prompt that names --fork-session",
    ["--resume", "/work/copy.jsonl", "-p", "explain --fork-session"],
    { argv: false, line: false },
  ],
  ["an option that nobody knows", ["--resume", ID, "--carry-over"], { argv: false, line: false }],
])(
  "a process that goes on with %s adds only its own words where that shows it",
  (_what, words, own) => {
    expect(addsOnlyItsOwnWords({ argv: ["claude", ...words] })).toBe(own.argv)
    expect(addsOnlyItsOwnWords({ line: ["claude", ...words].join(" ") })).toBe(own.line)
  },
)
