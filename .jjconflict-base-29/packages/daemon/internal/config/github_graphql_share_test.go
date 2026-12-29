package config

import (
	"testing"
)

func TestGitHubGraphQLShareTakesAShareOfAWhole(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  float64
	}{
		{"0.01", 0.01},
		{"0.25", 0.25},
		{"0.5", 0.5},
		{"1", 1},
		{"1.0", 1},
	} {
		t.Run(tc.value, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"github_graphql_share: "+tc.value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if cfg.GitHubGraphQLShare != tc.want {
				t.Errorf("GitHubGraphQLShare = %v, want %v", cfg.GitHubGraphQLShare, tc.want)
			}
		})
	}
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.GitHubGraphQLShare != DefaultGitHubGraphQLShare || DefaultGitHubGraphQLShare != 0.5 {
		t.Errorf("GitHubGraphQLShare with no key = %v, want the default, 0.5", cfg.GitHubGraphQLShare)
	}
}

func TestGitHubGraphQLShareRefuses(t *testing.T) {
	const outside = "github_graphql_share must be at least 0.01 and at most 1"
	for _, tc := range []struct {
		value string
		want  string
	}{
		{"0", outside},
		{"-0.5", outside},
		{"0.001", outside},
		{"0.0099", outside},
		{"0.000000000001", outside},
		{"1.5", outside},
		{".nan", outside},
		{".NaN", outside},
		{".inf", outside},
		{"+.inf", outside},
		{"-.inf", outside},
		{"NaN", "github_graphql_share must be a number"},
		{"Infinity", "github_graphql_share must be a number"},
		{"1/4", "github_graphql_share must be a number"},
		{"\"0.5\"", "github_graphql_share must be a number"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+"github_graphql_share: "+tc.value+"\n"), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Errorf("LoadForValidation error = %v, want %q", err, tc.want)
			}
		})
	}
}
