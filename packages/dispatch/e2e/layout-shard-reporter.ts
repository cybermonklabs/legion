import ShardReporter from "./shard-reporter";

export default class LayoutShardReporter extends ShardReporter {
  constructor() {
    super({ weightsFile: "layout-shard-weights.json" });
  }
}
