# The model_outcomes_test filter's gate: what job test reads.
GATE = harness("model_outcomes_test", "Test the model jobs' outcome lines (a stand-in go and spec-check)",
               f"{SCRIPTS}/model-outcomes.test.sh", [
    (f"{SCRIPTS}/model-outcomes.sh", "the script under test"),
])
