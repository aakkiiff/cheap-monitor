package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

type dockerContainer struct {
	ID     string   `json:"Id"`
	Names  []string `json:"Names"`
	State  string   `json:"State"`
	Status string   `json:"Status"`
}

func checkContainers() ([]dockerContainer, error) {
	resp, err := dockerHTTPClient.Get("http://localhost/containers/json?all=true")
	if err != nil {
		return nil, fmt.Errorf("docker api: %s", err)
	}
	defer resp.Body.Close()

	var all []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&all); err != nil {
		return nil, fmt.Errorf("docker parse: %s", err)
	}

	var bad []dockerContainer
	for _, ctr := range all {
		if ctr.State == "exited" || ctr.State == "dead" || ctr.State == "removing" {
			bad = append(bad, ctr)
			continue
		}
		if strings.Contains(ctr.Status, "unhealthy") {
			bad = append(bad, ctr)
		}
	}
	return bad, nil
}
