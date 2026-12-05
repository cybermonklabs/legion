# The dispatch_browser_reading_rows_test filter's gate: what job test reads.
GATE = harness("dispatch_browser_reading_rows_test", "Test the browser lane's reading of its rows",
        f"{SCRIPTS}/dispatch-browser-reading-rows.test.sh", [
    (f"{SCRIPTS}/dispatch-browser-reading-rows.sh", "the script under test"),
    (BROWSER_REPORT_ACTION,
     "the harness runs the script through the report action's own call, the run: line of the step "
     "\"Reading one, the rows\", and reads the ids of the download and selection steps whose "
     "conclusions that line passes"),
])
