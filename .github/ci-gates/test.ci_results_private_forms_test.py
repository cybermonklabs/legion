# The ci_results_private_forms_test filter's gate: what job test reads.
GATE = harness("ci_results_private_forms_test", "Test the check and the masks of the CI results secret (placeholder values)",
        f"{SCRIPTS}/ci-results-private-forms.test.sh", [
    (f"{SCRIPTS}/ci-results-private-forms.sh",
     "the script under test: it checks CI_RESULTS_CONFIG and prints the forms the push workflow that reports CI results masks"),
])
