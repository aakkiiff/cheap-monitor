package main

import (
	"fmt"
	"log/slog"
	"math"
	"math/rand"
	"time"
)

func retry(name string, fn func() error, maxAttempts int, baseDelay time.Duration) error {
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := fn(); err != nil {
			lastErr = err
			if attempt == maxAttempts {
				slog.Error("failed after retries", "fn", name, "attempts", attempt, "error", err)
				return lastErr
			}
			delay := time.Duration(float64(baseDelay)*math.Pow(2, float64(attempt-1))) + time.Duration(rand.Float64()*500)*time.Millisecond
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
			slog.Warn("attempt failed, retrying", "fn", name, "attempt", fmt.Sprintf("%d/%d", attempt, maxAttempts), "error", err, "retry_in", delay)
			time.Sleep(delay)
			continue
		}
		return nil
	}
	return lastErr
}
