/** Job: the module the module-timing fixture's global setup imports in the cleanup it returns,
 *  inside the `global-cleanup` witness, so the tests can hold that the collector bills its first
 *  load to that cleanup's span. */
export const cleanupDependency = true;
