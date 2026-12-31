package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"time"
)

const ecsMetadataURI = "ECS_CONTAINER_METADATA_URI_V4"

var (
	ecsMetadataPath = regexp.MustCompile(`^/v4/[A-Za-z0-9_-]+$`)
	ecsTaskARN      = regexp.MustCompile(`^(arn:aws(?:-[a-z0-9]+)*:ecs:[a-z0-9-]+:[0-9]{12}:)task/([A-Za-z0-9_-]{1,255})/[0-9a-f]{32}$`)
)

func ecsTaskARNUsage(stderr io.Writer) {
	stderrf(stderr, "usage: envoy-infra ecs-task-arn\n")
}

func runECSTaskARN(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		ecsTaskARNUsage(stderr)
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
			return 0
		}
		return 2
	}
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	id, err := readECSTaskARN(ctx, client, os.Getenv(ecsMetadataURI))
	if err == nil {
		_, err = fmt.Fprintln(stdout, id)
	}
	if err != nil {
		stderrf(stderr, "envoy-infra ecs-task-arn: %v\n", err)
		return 1
	}
	return 0
}

func readECSTaskARN(ctx context.Context, client *http.Client, metadataURI string) (string, error) {
	endpoint, err := url.Parse(metadataURI)
	if err != nil || endpoint.Scheme != "http" || endpoint.Hostname() != "169.254.170.2" ||
		endpoint.Port() != "" && endpoint.Port() != "80" || endpoint.User != nil || endpoint.RawPath != "" ||
		endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "" || !ecsMetadataPath.MatchString(endpoint.Path) {
		return "", fmt.Errorf("%s must name the ECS task metadata v4 endpoint", ecsMetadataURI)
	}
	endpoint.Path += "/task"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", errors.New("cannot form the ECS task metadata request")
	}
	res, err := client.Do(req)
	if err != nil {
		if urlErr, ok := err.(*url.Error); ok {
			err = urlErr.Err
		}
		return "", fmt.Errorf("read ECS task metadata: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ECS task metadata returned HTTP %d", res.StatusCode)
	}
	const maxMetadataBytes = 1 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxMetadataBytes+1))
	if err != nil {
		return "", fmt.Errorf("read ECS task metadata: %w", err)
	}
	var task struct {
		Cluster string
		TaskARN string
	}
	if len(body) > maxMetadataBytes || json.Unmarshal(body, &task) != nil {
		return "", errors.New("ECS did not return one valid task metadata object")
	}
	parts := ecsTaskARN.FindStringSubmatch(task.TaskARN)
	if len(parts) != 3 || task.Cluster != parts[2] && task.Cluster != parts[1]+"cluster/"+parts[2] {
		return "", errors.New("ECS metadata did not identify one task in its cluster")
	}
	return task.TaskARN, nil
}
