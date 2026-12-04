/** Job: a shell driver that sleeps a fixed time passes or fails on how fast the machine is, and
 *  no runner says which drivers do, so this rule names each fixed sleep in a shell file.
 *
 *  An item is a command line (`shellParts`) of a shell file of `packages/dispatch`, one of whose
 *  commands (`commandsOf`: after `;`, `&&`, `||`, `do`, `then`, `{` and the rest, and inside a
 *  `$(…)`) is `sleep` with a fixed time as its first argument: a number of seconds, whole or not,
 *  with or without its unit (`sleep 5`, `sleep 0.2`, `sleep 1s`). Its content is the line, made one
 *  line. A sleep of a variable (`sleep "$delay"`), a comment, a here-document's text and `sleep`
 *  as an argument (`require_commands sleep`, `command -v sleep`) are none.
 */

import { commandsOf, isShellFile, oneLine, perFile, type Rule, shellParts } from "../rule";

const fixedTime = /^(?:\d+(?:\.\d*)?|\.\d+)[smhd]?$/;

export const rule: Rule = {
  id: "shell-sleep",
  summary: "a shell line that sleeps for a fixed time, by the line",
  reads: ["shell"],
  counts: false,
  find: perFile((file) => {
    if (!isShellFile(file.path)) return [];
    return shellParts(file.text)
      .filter(
        (part) =>
          !part.heredoc &&
          commandsOf(part.text).some(
            ({ name, args: [time] }) =>
              name === "sleep" && time !== undefined && fixedTime.test(time)
          )
      )
      .map((part) => oneLine(part.text));
  }),
};
