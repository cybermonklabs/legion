/** Job: the module the module-timing fixture's global teardown imports inside its
 *  `global-teardown` witness, so the tests can hold that the collector bills its first load to the
 *  teardown's span. */
export const teardownDependency = true;
