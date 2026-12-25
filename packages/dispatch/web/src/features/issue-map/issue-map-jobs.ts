import type { IssueMapResponse } from "@legion/contracts";
import ELK from "elkjs/lib/elk-api.js";

import { arrangeIssueMap, type IssueMapLayout } from "./issue-map-layout";
import type { MapProfile } from "./issue-map-profile";

export function requestMapLayout(
  answer: IssueMapResponse,
  profile: MapProfile,
  receive: (layout: IssueMapLayout | null) => void
): () => void {
  let worker: Worker | undefined;
  let waiting = true;
  const stop = () => {
    waiting = false;
    worker?.terminate();
    worker = undefined;
  };
  const finish = (layout: IssueMapLayout | null) => {
    if (!waiting) return;
    stop();
    receive(layout);
  };

  void arrangeIssueMap(answer, profile, (graph) => {
    const nativeWorker = new Worker(new URL("./issue-map.worker.ts", import.meta.url), {
      type: "module",
    });
    worker = nativeWorker;
    nativeWorker.addEventListener("error", () => finish(null), { once: true });
    return new ELK({ workerFactory: () => nativeWorker }).layout(graph);
  }).then(finish, () => finish(null));
  return stop;
}
