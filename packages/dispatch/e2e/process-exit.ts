const { execve } = process;

/** @internal https://github.com/nodejs/node/issues/64274, fixed in Node 26.15.1 */
if (execve !== undefined) {
  Object.assign(process, {
    reallyExit: (code: number): never =>
      execve.call(process, "/bin/sh", ["sh", "-c", `exit ${code}`], {}),
  });
}

export {};
