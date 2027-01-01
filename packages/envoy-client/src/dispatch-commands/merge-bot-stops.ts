import type { MergeBotStops } from "../dispatch-http";
import { printsJson } from "./as-of";
import type { DispatchToolResult, SessionContext } from "./context";
import { refusalWithCode } from "./failures";
import { stoppedBy } from "./merge-bot-stop";

function stopsText({ stops }: MergeBotStops): string {
  if (stops.length === 0) return "No stop of the merge bot's landings stands.";
  return [
    `Merge bot landings stopped in ${stops.length === 1 ? "1 repository" : `${stops.length} repositories`}:`,
    ...stops.map((stop) => `- ${stop.repo} ${stoppedBy(stop)}`),
  ].join("\n");
}

export async function mergeBotStopsCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args, newClient } = context;
  let answer: MergeBotStops;
  try {
    answer = await newClient().mergeBotStops();
  } catch (error) {
    throw refusalWithCode(error);
  }
  return {
    text: printsJson(args) ? JSON.stringify(answer, null, 2) : stopsText(answer),
    details: { repos: answer.stops.map((stop) => stop.repo) },
  };
}
