# The model_plan_workflow filter's gate: what job model-plan-workflow reads, the plan-workflow
# model's fast check. Its steps are two jobs of .github/workflows/ci-job-models.yaml, the file every
# model's jobs share: model-plan-workflow, the Quint legs, and model-plan-workflow-gen, the
# generators' tests and typecheck.
job = "model-plan-workflow"
gen = "model-plan-workflow-gen"
workflow = job_file(job)
GATE = gate("model_plan_workflow", job, reads=reads(
    ("tests/models/plan-workflow/**", f"{at(job, 'Typecheck plan_workflow.qnt')} and every other Quint step of the legs "
                                      "read the model's modules, its tests, its corpus and its plans; "
                                      f"{at(gen, 'Test the generators', workflow)} and "
                                      f"{at(gen, 'Typecheck the generators', workflow)} read gen/ and its tsconfig.json"),
    (".github/actions/dispatch-results/**", f"{at(job, 'Report the checks leg to Dispatch')} and "
                                            f"{at(gen, 'Report the generators checks to Dispatch', workflow)}"),
) + install_model_tools(job, workflow, "Install the pinned Quint")
  + bun_job(gen, workflow) + bun_test_run(gen, "Test the generators", workflow))
