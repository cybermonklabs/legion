import { runSurfaceLauncher } from "./surface-child";

// The worker that launches a surface child runs this file, not the service's entry, so it loads
// only the launcher: the service's modules stay in the service and in the child.
runSurfaceLauncher();
