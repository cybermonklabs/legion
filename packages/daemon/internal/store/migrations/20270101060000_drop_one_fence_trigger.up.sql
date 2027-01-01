-- Control for INFRA-9179 round eight: a previous release without one of the 12 fence triggers.
drop trigger task_take_requests_tree_fence on task_take_requests;
