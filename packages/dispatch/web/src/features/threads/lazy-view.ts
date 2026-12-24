import { lazy } from "react";

export const LazyThreadsView = lazy(() =>
  import("../issue-page/threads/ThreadsView").then(({ ThreadsView }) => ({ default: ThreadsView }))
);
