type TodaysFrameModule = typeof import("../issue/TodaysIssueFrame");

let loading: Promise<TodaysFrameModule> | undefined;
let loaded: TodaysFrameModule | undefined;

export function loadTodaysFrame(): Promise<TodaysFrameModule> {
  loading ??= import("../issue/TodaysIssueFrame").then((module) => {
    loaded = module;
    return module;
  });
  return loading;
}

export function loadedTodaysFrame(): TodaysFrameModule | undefined {
  return loaded;
}
