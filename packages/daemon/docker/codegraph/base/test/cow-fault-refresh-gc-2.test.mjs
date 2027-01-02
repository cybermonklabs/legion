// The reader refresh stopped by a gc pass and a kill at each of its calls, part 2 of 2 (fault-sweep.mjs).
import { refreshSweep } from "./fault-sweep.mjs";

refreshSweep("gc-kill", 2, 2);
