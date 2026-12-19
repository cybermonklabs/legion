import type { AgentStreamSubagent } from "@legion/contracts";
import { type ComponentType, createContext } from "react";

/**
 * What a part reads beyond its message: the session the view shows, whose history requests bring
 * an image's bytes and a subagent's own rows, the subagents that session started, which those rows
 * draw under the calls that started them, and the component that draws those rows. The thread
 * supplies that component, so the task card, which a subagent's rows draw again, draws rows
 * without importing them.
 */
export interface AgentReads {
  readonly sessionId: string;
  readonly subagents: readonly AgentStreamSubagent[] | undefined;
  readonly Transcript: ComponentType<{
    readonly cursor: string;
    readonly label: string;
    readonly sessionId: string;
    readonly subagents: readonly AgentStreamSubagent[] | undefined;
  }>;
}

export const AgentReadsContext = createContext<AgentReads | null>(null);
