import type { Subprocess } from "bun";
import { releaseAll, stopProcess } from "../envoy-stack";

class Stopping extends Error {}

export interface Lifetime {
  acquire<T>(
    doing: string,
    make: () => Promise<T>,
    release: (value: T) => Promise<void>
  ): Promise<T>;
  hold(doing: string, release: () => Promise<void>): void;
  refuseOnceStopping(doing: string): void;
  stop(): Promise<void>;
}

export function lifetime(what: string): Lifetime {
  const acquiring = new Set<Promise<unknown>>();
  const releases: (() => Promise<void>)[] = [];
  let stopping: Promise<void> | undefined;
  const refuseOnceStopping = (doing: string): void => {
    if (stopping !== undefined) throw new Stopping(`Not ${doing}: ${what} is stopping`);
  };
  const stopAll = async (): Promise<void> => {
    const outcomes = await Promise.allSettled([...acquiring]);
    const failures: unknown[] = [];
    for (const outcome of outcomes) {
      if (outcome.status === "rejected" && !(outcome.reason instanceof Stopping)) {
        failures.push(outcome.reason);
      }
    }
    try {
      await releaseAll(releases, `the releases of ${what}`);
    } catch (error) {
      failures.push(error);
    }
    if (failures.length === 1) throw failures[0];
    if (failures.length > 1) {
      throw new AggregateError(
        failures,
        `${failures.length} acquisition or cleanup failures in ${what}`
      );
    }
  };
  async function acquire<T>(
    doing: string,
    make: () => Promise<T>,
    release: (value: T) => Promise<void>
  ): Promise<T> {
    refuseOnceStopping(doing);
    const made = make().then((value) => {
      releases.push(() => release(value));
      return value;
    });
    acquiring.add(made);
    try {
      const value = await made;
      refuseOnceStopping(`going on after ${doing}`);
      return value;
    } finally {
      acquiring.delete(made);
    }
  }
  return {
    acquire,
    hold(doing, release) {
      refuseOnceStopping(doing);
      releases.push(release);
    },
    refuseOnceStopping,
    stop() {
      stopping ??= stopAll();
      return stopping;
    },
  };
}

export async function stopChild(child: Subprocess): Promise<void> {
  if (child.exitCode === null && child.signalCode === null) await stopProcess(child, "SIGINT");
}
