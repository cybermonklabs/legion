export const CODEX_COMMAND = "codex";
export const CODEX_SENTENCE = "Start, resume or fork a Codex session with Dispatch.";
export const CODEX_HELP = "Usage: dispatch codex [resume <thread-id> | fork <thread-id>]";

export function codexHelp(): string {
  return CODEX_HELP;
}
