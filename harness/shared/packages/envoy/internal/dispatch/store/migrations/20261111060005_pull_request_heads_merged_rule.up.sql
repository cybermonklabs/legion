-- replaces: 20261111060005_pull_request_heads_merged_rule.up.sql sha256:19f0e0b996f4133757653e7bb64f4d1574da9401c43971293fa8c5000a8e5a0d
-- replaces: 20261111060005_pull_request_heads_merged_rule.up.sql sha256:27bccd1f94e4a292755582165e50add74714b5bb9adc249b87af767337eafdfb
-- replaces: 20261111060005_pull_request_heads_merged_rule.up.sql sha256:9ce75f69bad91b5357145192244f2b90f5502e6d9e11b4e79f42eae90425d7a0
-- replaces: 20261111060005_pull_request_heads_merged_rule.up.sql sha256:5bbf3dda83b1a7df0180afb66ebc1d5b38de0ffd62d8ee16799017098f544f6e
drop index pull_request_heads_merged_unread;
create index pull_request_heads_merged_unread on pull_request_heads (repo, number)
  where state = 'merged' and issue_key is null and checked_at is null;
create index pull_request_heads_merged_rule on pull_request_heads (attribution_rule, repo, number)
  where state = 'merged';
