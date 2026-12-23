#!/usr/bin/env bun
// Writes <content dir>/dispatch/reference/tools.md: one section per Dispatch spec
// (packages/contracts/src/dispatch-tools.ts), each the command's description, its flags and its
// example as a command line, all from packages/envoy-client/src/dispatch-command.ts, the code
// `dispatch <command> --help` prints them with, so the page and the help cannot drift. Then one
// section for each command no spec defines (`COMMANDS_OUTSIDE_THE_SPECS` in dispatch-command.ts:
// `dispatch proxy`, `dispatch login` and `dispatch envoy-credential`): its shell help.
// Contract: scripts/generate.ts.
import { dispatchToolSpecs } from "../../../packages/contracts/src/dispatch-tools.ts";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlagTable,
  commandHelp,
  commandLine,
  commandName,
} from "../../../packages/envoy-client/src/dispatch-command.ts";
import { fence, inline, writePage } from "./lib/markdown.ts";

function render(): string {
  const outside = COMMANDS_OUTSIDE_THE_SPECS.map(({ name }) => `\`dispatch ${name}\``).join(", ");
  const lines = [
    `Run \`dispatch <command> --help\` for a command's flags and an example. This reference lists all ${dispatchToolSpecs.length + COMMANDS_OUTSIDE_THE_SPECS.length} shell commands. See \`dispatch --help\` for the exit codes of Dispatch calls. The shell-only commands (${outside}) list their own exit codes below.`,
    "",
  ];
  for (const spec of dispatchToolSpecs) {
    lines.push(`## dispatch ${commandName(spec.name)}`, "", inline(spec.description), "");
    if (spec.name === "dispatch_config") {
      lines.push(
        "CLI usage and arguments:",
        "",
        "```text",
        commandHelp(spec.name).trimEnd(),
        "```",
        ""
      );
      continue;
    }
    lines.push("| Flag | What it sends |", "| --- | --- |");
    for (const row of commandFlagTable(spec.name)) {
      const text = inline(row.text, true).replace(/\s*\n\s*/g, " ");
      lines.push(`| ${inline(`\`${row.flag}\``, true)} | ${text} |`);
    }
    lines.push("");
    if ("validation" in spec && spec.validation) {
      lines.push(`**Rule:** ${inline(spec.validation.message)}`, "");
    }
    const example = commandLine(spec.name, spec.example as Record<string, unknown>);
    lines.push("Example:", "", "```sh", example, "```", "");
  }
  for (const { name, help } of COMMANDS_OUTSIDE_THE_SPECS) {
    const text = help().trimEnd();
    const helpFence = fence(text);
    lines.push(
      `## dispatch ${name}`,
      "",
      `Run \`dispatch ${name} --help\` to print this help.`,
      "",
      `${helpFence}text`,
      text,
      helpFence,
      ""
    );
  }
  return lines.join("\n");
}

writePage({
  path: "dispatch/reference/tools.md",
  title: "The dispatch command",
  description: "Dispatch shell commands, flags and examples.",
  sources: [
    "packages/contracts/src/dispatch-tools.ts",
    "packages/envoy-client/src/dispatch-command.ts",
    "packages/envoy-client/src/dispatch-proxy-command.ts",
    "packages/envoy-client/src/dispatch-login-command.ts",
  ],
  body: render,
});
