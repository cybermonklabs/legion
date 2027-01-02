//go:build testhooks

package apitest

var _ = AddRows(GetWriteDrives, "GetWriteDrives", map[string]RowDrive{
	AgentTaskReadRow: {
		Target:    "/api/internal/agents/$taskSession/task",
		Statement: StatementOf(`\bupdate\s+workflow_run_launches\s+set\s+task_text_read_at\b`),
		Stored:    "select count(*) from workflow_run_launches where session = '$taskSession' and task_text_read_at is not null",
	},
})
