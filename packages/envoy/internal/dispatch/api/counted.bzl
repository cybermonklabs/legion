"""The tests api_norace_counted_test runs from api_counted_test_binary: the two walks of the list
of terms whose plain build counts each walk's statements (spec_form_terms_counted_test.go).
BUILD.bazel loads COUNTED for that part's -test.run, and a native leg that ran this package would
leave them out (.github/scripts/go_legs.py --counted), since a plain go test of one in a CI job
fails (internal/countedtest)."""

COUNTED = [
    "TestTheListOfTwoDocumentsThatDefineTheSameTermsIsMadeInWorkInProportionToItsTerms",
    "TestTheWalksOfTheListGrowInProportionToWhatTheyRead",
]
