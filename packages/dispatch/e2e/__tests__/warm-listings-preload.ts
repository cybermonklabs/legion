/** Job: Bun's per-file preload warms the listings before any row's guard starts. A rejection
 * fails only that file, while the cache's per-key producer lock shares work across workers.
 */
import { warmBeforeFile } from "../tools/warm-listings";

await warmBeforeFile(process.argv);
