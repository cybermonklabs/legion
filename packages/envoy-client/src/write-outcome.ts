export type WriteState = "nothing-sent" | "may-have-landed";

export type WriteEvent =
  | "uncommitted-401"
  | "applied"
  | "judged"
  | "unjudged"
  | "redirect"
  | "foreign-2xx"
  | "body-broken"
  | "body-malformed"
  | "may-have-run"
  | "in-flight"
  | "try-later"
  | "silence"
  | "reset"
  | "unreached"
  | "no-credential"
  | "no-credential-final"
  | "dead-token"
  | "no-route"
  | "deadline-in-flight"
  | "deadline"
  | "cancelled-in-flight"
  | "cancelled"
  | "exhausted"
  | "proxy-refused"
  | "proxy-failed"
  | "proxy-unsettled";

export type WriteAction = "settle" | "retry" | "retry-at-once" | "retry-route" | "end";

export interface WriteStep {
  readonly state: WriteState;
  readonly action: WriteAction;
}

const landed = (action: WriteAction): WriteStep => ({ state: "may-have-landed", action });
const nothing = (action: WriteAction): WriteStep => ({ state: "nothing-sent", action });

export const WRITE_TRANSITIONS: {
  readonly [E in WriteEvent]: { readonly [S in WriteState]: WriteStep };
} = {
  "uncommitted-401": { "nothing-sent": landed("end"), "may-have-landed": landed("end") },
  applied: { "nothing-sent": nothing("settle"), "may-have-landed": landed("settle") },
  judged: { "nothing-sent": nothing("settle"), "may-have-landed": landed("settle") },
  unjudged: { "nothing-sent": nothing("end"), "may-have-landed": landed("end") },
  redirect: { "nothing-sent": nothing("end"), "may-have-landed": landed("end") },
  "foreign-2xx": { "nothing-sent": landed("end"), "may-have-landed": landed("end") },
  "body-broken": { "nothing-sent": landed("retry"), "may-have-landed": landed("retry") },
  "body-malformed": { "nothing-sent": landed("retry"), "may-have-landed": landed("retry") },
  "may-have-run": { "nothing-sent": landed("retry"), "may-have-landed": landed("retry") },
  "in-flight": { "nothing-sent": landed("retry"), "may-have-landed": landed("retry") },
  "try-later": { "nothing-sent": nothing("retry"), "may-have-landed": landed("retry") },
  silence: { "nothing-sent": landed("retry"), "may-have-landed": landed("retry") },
  reset: { "nothing-sent": landed("retry"), "may-have-landed": landed("retry") },
  unreached: { "nothing-sent": nothing("retry"), "may-have-landed": landed("retry") },
  "no-credential": { "nothing-sent": nothing("retry"), "may-have-landed": landed("retry") },
  "no-credential-final": { "nothing-sent": nothing("end"), "may-have-landed": landed("end") },
  "dead-token": {
    "nothing-sent": nothing("retry-at-once"),
    "may-have-landed": landed("retry-at-once"),
  },
  "no-route": { "nothing-sent": nothing("retry-route"), "may-have-landed": landed("retry-route") },
  "deadline-in-flight": { "nothing-sent": landed("end"), "may-have-landed": landed("end") },
  deadline: { "nothing-sent": nothing("end"), "may-have-landed": landed("end") },
  "cancelled-in-flight": { "nothing-sent": landed("end"), "may-have-landed": landed("end") },
  cancelled: { "nothing-sent": nothing("end"), "may-have-landed": landed("end") },
  exhausted: { "nothing-sent": nothing("end"), "may-have-landed": landed("end") },
  "proxy-refused": { "nothing-sent": nothing("end"), "may-have-landed": landed("end") },
  "proxy-failed": { "nothing-sent": nothing("retry"), "may-have-landed": landed("retry") },
  "proxy-unsettled": { "nothing-sent": landed("retry"), "may-have-landed": landed("retry") },
};

export function writeStep(state: WriteState, event: WriteEvent, writes: boolean): WriteStep {
  const step = WRITE_TRANSITIONS[event][state];
  return writes ? step : nothing(step.action);
}
