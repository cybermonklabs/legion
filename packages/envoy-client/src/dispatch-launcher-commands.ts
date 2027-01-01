export const REPORT_COMMAND = "report";
export const DECLARE_WAIT_COMMAND = "declare-wait";
export const TASK_START_COMMAND = "task start";
export const OLD_START_TASK_COMMAND = "start-task";

export const LAUNCHER_COMMANDS = [
  {
    name: "agent",
    sentence: "Show the agent identity from the launcher",
    help: () =>
      "dispatch agent\n\nShow the agent identity from the launcher.\nRequires ENVOY_LAUNCHER_SOCKET.",
  },
  {
    name: TASK_START_COMMAND,
    sentence: "Read this session's task assignment from Dispatch",
    help: () =>
      "dispatch task start\n\nRead this session's task assignment from Dispatch.\nPrints the task text to stdout on success.\nWrites task.json to the saved directory.\nRequires ENVOY_LAUNCHER_SOCKET.",
  },
  {
    name: DECLARE_WAIT_COMMAND,
    sentence: "Save a wait to the durable store, then declare it",
    help: () =>
      "dispatch declare-wait --body <json>\ndispatch declare-wait --body-file <path | ->\ndispatch declare-wait --waiting-on <text> --wake-at <iso> --own-job | --no-own-job\n\nSave a wait to the durable store, then declare it to the launcher.\nThe wait is saved atomically before declaring.\nRequires ENVOY_LAUNCHER_SOCKET.",
  },
  {
    name: REPORT_COMMAND,
    sentence: "Save a report to the durable store, then send it",
    help: () =>
      "dispatch report --body <json>\ndispatch report --body-file <path | ->\n\nSave a report to the durable store, then send it.\nIn a managed session, the identity comes from the launcher.\nThe report is saved before sending; the launcher retries the saved bytes with the same key.",
  },
] as const;
