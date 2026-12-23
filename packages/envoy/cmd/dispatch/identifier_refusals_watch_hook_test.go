package main

// watchTestOutput, which only the e2e build sets (watchIdentifierRunOutput), puts the identifier
// refusals watchdog's pipe in place of standard output and standard error. TestMain calls it before
// m.Run, since the testing package takes os.Stdout as its writer as m.Run starts, and calls the
// drain it returns once the tests and cmdtest's cleanup have written their last byte.
var watchTestOutput func() (drain func())
