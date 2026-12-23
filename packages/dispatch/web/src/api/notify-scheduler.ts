import { defaultScheduler } from "@tanstack/react-query";

export interface OneTaskScheduler {
  (notify: () => void): void;
  queued(): number;
}

export function oneTaskNotifications(
  later: (run: () => void) => void = defaultScheduler,
  report: (error: unknown) => void = reportError
): OneTaskScheduler {
  let waiting: (() => void)[] = [];
  const tellWaiting = () => {
    const queued = waiting;
    waiting = [];
    for (const tell of queued) {
      try {
        tell();
      } catch (error) {
        report(error);
      }
    }
  };
  const schedule = (notify: () => void) => {
    waiting.push(notify);
    if (waiting.length === 1) later(tellWaiting);
  };
  return Object.assign(schedule, { queued: () => waiting.length });
}
