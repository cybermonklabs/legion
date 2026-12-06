# The merge_window_image filter, kept by hand: gates ci-job-merge-window-image.yaml's image build; .github/scripts/check-image-trigger-paths.sh proves it covers every file the build reads.
EXCLUDED = excluded('merge_window_image', "gates ci-job-merge-window-image.yaml's image build; .github/scripts/check-image-trigger-paths.sh proves it covers every file the build reads", [
    '.github/workflows/ci.yaml',
    '.github/workflows/ci-job-ci-filters.yaml',
    '.github/ci-gates/merge-window-image.py',
    '.github/workflows/ci-job-merge-window-image.yaml',
    '.dockerignore',
    'packages/envoy/docker/merge-window.Dockerfile',
    'scripts/go-third-party-notices.sh',
    'scripts/assemble-third-party-notices.sh',
    'packages/envoy/go.mod',
    'packages/envoy/go.sum',
    'packages/envoy/cmd/merge-window/**',
    'packages/envoy/internal/dispatch/mergewindow/conflicts/**',
    'packages/envoy/internal/logging/**',
    '!packages/envoy/**/*_test.go',
])
