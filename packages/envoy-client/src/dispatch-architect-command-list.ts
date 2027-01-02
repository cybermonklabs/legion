export const PLAN_REGISTER_COMMAND = "plan register";
export const TASK_TAKE_COMMAND = "task take";
export const ISSUE_CLOSE_COMMAND = "issue close";

const NEEDS =
  "The command runs as your own session, with the login of every other dispatch command. Dispatch refuses a worker, an architect that was replaced, and the architect of another tree.\n--dry-run prints the request and asks nobody. The command reads each value in angle brackets from Dispatch or makes it.";

export const ARCHITECT_COMMANDS = [
  {
    name: PLAN_REGISTER_COMMAND,
    sentence: "Register a version of an issue's plan",
    help: () =>
      `dispatch plan register --issue <key> --document <slug or ID> --version <n> [--cancellations <json>] [--transfers <json>] [--archives <json>] [--dry-run]\n\nRegister a version of an issue's plan. Dispatch reads the tasks from the plan_task blocks of that version, and refuses a plan with a task that cannot run. Prints the registered version and its tasks.\nThe version number must be above the registered one, also when the new plan is another document.\n\n--cancellations  A list of {"task", "reason"}: each running task that the new version stops.\n--transfers      A list of {"task", "binding"}: each task that keeps its work under a new binding.\n--archives       A list of {"task", "repository", "tag", "commit"}: where the work of a removed task is kept.\n\nOnly the architect that owns the issue's plan can do this, or the one whose team took the task @plan of the issue. The issue's own architect owns the plan, and the nearest architect above it where it has none.\n${NEEDS}`,
  },
  {
    name: TASK_TAKE_COMMAND,
    sentence: "Take a ready task of another issue for your own team",
    help: () =>
      `dispatch task take --issue <key> --task <ID or key> [--dry-run]\n\nTake a ready task of another issue for your own team. Name it by its ID in the plan of that issue, or by its key. Use the task @plan for work on the plan itself.\nThe Legion daemon starts the task. If it cannot, it gives the task back and sends you the reason as a message.\nThe task and its result stay on that issue.\n\nOnly the current architect of a running issue can do this.\n${NEEDS}`,
  },
  {
    name: ISSUE_CLOSE_COMMAND,
    sentence: "Close an issue that you own, once its work is verified",
    help: () =>
      `dispatch issue close --issue <key> --reason <text> [--dry-run]\n\nClose an issue that you own, once its work is verified. It can be a root or a child. Dispatch closes it when its work is merged, its checks passed and nothing of it is open. Otherwise the issue stays open, and the command prints what holds it.\n\n--reason  What you say about the close. Dispatch posts it as your comment when it closes the issue.\n\nAn agent can do this only as the architect of the issue or of an issue above it.\n${NEEDS}`,
  },
] as const;
