import { projectsOnCommandLine } from "../configurations";

export const stubRecordVariable = "DISPATCH_E2E_STUB_RECORD";

export function stubRecording(env: NodeJS.ProcessEnv = process.env): boolean {
  return (env[stubRecordVariable] ?? "") === "1";
}

export const stubOnlyVariable = "DISPATCH_E2E_STUB_ONLY";

export interface StubSelection {
  readonly recording: boolean;
  readonly declared: boolean;
  readonly holdsStubRow: boolean;
  readonly onlyStub: boolean;
}

export function stubSelection(options: {
  argv: readonly string[];
  env: NodeJS.ProcessEnv;
  processes: number;
  projects: readonly string[];
}): StubSelection {
  const { argv, env, processes, projects } = options;
  const recording = stubRecording(env);
  const deployed = (env.PLAYWRIGHT_BASE_URL ?? "") !== "";
  const named = projectsOnCommandLine(argv);
  const stubbed = projects.map((project) => project.toLowerCase());
  const unresolved = named.filter((project) => project.includes("*"));
  const declared = processes === 1 && !deployed;
  const holdsStubRow =
    declared &&
    (named.length === 0 ||
      unresolved.length > 0 ||
      named.some((project) => stubbed.includes(project)));
  const onlyStub =
    env[stubOnlyVariable] === "1" ||
    (declared &&
      !recording &&
      named.length > 0 &&
      unresolved.length === 0 &&
      named.every((project) => stubbed.includes(project)));
  if (onlyStub) env[stubOnlyVariable] = "1";
  return { declared, holdsStubRow, onlyStub, recording };
}
