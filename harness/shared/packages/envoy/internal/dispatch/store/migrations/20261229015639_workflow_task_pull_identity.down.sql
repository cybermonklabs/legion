alter table workflow_task_pull_requests
    drop column original_pull_request_id,
    drop column original_repository_id;
