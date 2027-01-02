export const PLAN_REGISTER_COMMAND = "plan register";
export const TASK_TAKE_COMMAND = "task take";
export const ISSUE_CLOSE_COMMAND = "issue close";

const NEEDS =
  "Only an agent that Legion started can run it: it signs the request with the key of its own process.\nA Legion daemon that does not take such a signature yet refuses it and changes nothing. There, use the tool that Legion gave you.\nRequires LEGION_DAEMON_URL, and LEGION_PROCESS_KEY_FILE or AGENT_SECRETS_KEY_DIR. Legion sets them.";

export const ARCHITECT_COMMANDS = [
  {
    name: PLAN_REGISTER_COMMAND,
    sentence: "Register a version of an issue's plan with the Legion daemon",
    help: () =>
      `dispatch plan register --issue <key> --document <slug or ID> --version <n> [--cancellations <json>] [--transfers <json>] [--archives <json>] [--dry-run]\n\nRegister a version of an issue's plan with the Legion daemon. Prints the registered version and its tasks.\n\n--cancellations  A list of {"task", "reason"}: the ID of each task that the new version cancels, and the reason. The new version can have no tasks.\n--transfers      A list of {"task", "binding"}: each task that keeps its work under a new binding.\n--archives       A list of {"task", "repository", "tag", "commit"}: where the work of a cancelled task is kept. Use the workflow task key in "task". The workflow read, dispatch api --path /api/v2/issues/<key>/workflow, gives that key as "tasks[].key". A cancelled task with unmerged work needs an archive. The archive is a remote tag that reaches the archive's "commit". The tag must also reach the head of each undelivered pull request of the task. If the task has an undelivered work report, the archive's "commit" is that report's commit. Otherwise, the archive's "commit" is the head of an undelivered pull request of the task.\n\nOnly the architect that owns the issue's plan can do this, or the one whose team took the task @plan of the issue. The issue's own architect owns the plan, and the one that manages the issue where it has none.\n${NEEDS}`,
  },
  {
    name: TASK_TAKE_COMMAND,
    sentence: "Take a ready task of another issue for your own team",
    help: () =>
      `dispatch task take --issue <key> --task <key or slug> [--dry-run]\n\nTake a ready task of another issue for your own team. Use the task @plan for work on the plan of that issue.\nThe task and its result stay on that issue.\n\nOnly an architect can do this.\n${NEEDS}`,
  },
  {
    name: ISSUE_CLOSE_COMMAND,
    sentence: "Ask for the verified close of an issue that you own",
    help: () =>
      `dispatch issue close --issue <key> --reason <text> [--dry-run]\n\nAsk for the verified close of an issue that you own, a root or a child. Dispatch closes the issue when its work is merged, its checks passed and nothing of it is open. Otherwise you get the reason as a message.\n\nOnly the issue's own architect, or one of an issue above it, can do this.\n${NEEDS}`,
  },
] as const;
