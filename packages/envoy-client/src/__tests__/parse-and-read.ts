import { type ParsedCommand, parseCommand, type TextFiles } from "../dispatch-command";

export function parseAndRead(argv: readonly string[], io: TextFiles): ParsedCommand {
  const parsed = parseCommand(argv);
  return parsed.kind === "pending" ? parsed.read(io) : parsed;
}
