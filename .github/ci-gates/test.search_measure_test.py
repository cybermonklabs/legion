# The search-measure helpers' tests, gated on a filter of their own: one case of stream_test.py
# copies through the real psql into a database of its own, so the step starts the runner image's
# own PostgreSQL before it runs them, and nothing but a change to these helpers should pay for
# that. The job's own filter takes this gate's reads too, as it takes every step gate's reads
# (ci_filter_coverage.gate_read_sets): a job's `if:` may test one changes output only, so without
# them a change to scripts/search-measure alone selected no job and this step - the one check
# that change is about - ran nowhere.
SEARCH_MEASURE_STEP = "Test the search-measure helpers"
GATE = gate("search_measure_test", "test", step=SEARCH_MEASURE_STEP, reads=reads(
    ("scripts/search-measure/**", f"{at('test', SEARCH_MEASURE_STEP)}: pg_test.py imports pg.py; "
                                  "stream_test.py imports harvest.py, load_fixture.py, corpus.py, dispatch_read.py and pg.py; "
                                  "measure_test.py runs run_search.py and analyze.py against a stand-in Dispatch; "
                                  "quality_set_test.py checks score_set.py and the frozen-set reader; "
                                  "quality_run_test.py checks saved runs against a stand-in Dispatch; "
                                  "quality_score_test.py checks measures, comparisons and item exclusions; "
                                  "quality_judge_test.py checks judge prompts, gateway calls and judgments versions; "
                                  "quality_outcome_test.py checks the production command, baseline comparisons and date exclusions; "
                                  "quality_gate_test.py checks both modes, verdict thresholds, rank losses and record history; "
                                  "quality_candidates_test.py runs quality_candidates.py against a stand-in Dispatch and a stand-in dispatch command"),
    (f"{ENVOY}/scripts/fixtures/pg-url.json", f"{at('test', SEARCH_MEASURE_STEP)}: `scripts/search-measure/pg_test.py#CORPUS` reads it"),
))
