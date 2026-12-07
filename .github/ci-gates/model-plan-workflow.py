# The model_plan_workflow filter's gate: what job model-plan-workflow reads, the plan-workflow
# model's fast check. Its steps are the job of the same id in .github/workflows/ci-job-models.yaml,
# the file every model's jobs share: the Quint legs, each Quint step one call of
# .github/scripts/quint-check.sh, the leg `gen`, the generators' tests and typecheck, and the
# outcomes step's build of spec-check.
job = "model-plan-workflow"
workflow = job_file(job)
GATE = gate("model_plan_workflow", job, runs=[model_outcomes_run(job)], reads=reads(
    ("tests/models/plan-workflow/**", f"{at(job, 'Typecheck plan_workflow.qnt')} and every other Quint step of the legs "
                                      "read the model's modules, its tests, its corpus and its plans; "
                                      f"{at(job, 'Test the generators')} and {at(job, 'Typecheck the generators')} "
                                      "read gen/ and its tsconfig.json"),
    (".github/scripts/quint-check.sh", f"{at(job, 'Typecheck plan_workflow.qnt')} and every other Quint step of the "
                                       "legs run it, so a change to it runs the checks that call it"),
) + install_model_tools(job, workflow, "Install the pinned Quint")
  + bun_job(job) + bun_test_run(job, "Test the generators")
  + setup_go(job, f"{ENVOY}/go.mod") + model_outcomes_reads(job))
