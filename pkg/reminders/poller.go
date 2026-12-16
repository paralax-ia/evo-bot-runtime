package reminders

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"
)

const (
	// DefaultTickSeconds is the default polling interval in seconds (SPEC-027).
	DefaultTickSeconds = 300
	// DefaultLockKey is the Redis SETNX key used to prevent concurrent replica runs.
	DefaultLockKey = "reminder:poller:lock"
)

// LockAcquirer abstracts a distributed lock (e.g. Redis SETNX with TTL).
type LockAcquirer interface {
	Acquire(ctx context.Context, key string, ttl time.Duration) (bool, error)
}

// TriggerFunc invokes the target agent (e.g. paralax-support via A2A) for one scan tick.
type TriggerFunc func(ctx context.Context) error

// Poller periodically triggers appointment reminder scans under a distributed lock.
type Poller struct {
	interval time.Duration
	lockKey  string
	lockTTL  time.Duration
	locker   LockAcquirer
	trigger  TriggerFunc
	logger   *log.Logger
}

// TickIntervalFromEnv parses REMINDER_TICK_SECONDS from the environment,
// falling back to DefaultTickSeconds (300s) when unset or invalid.
func TickIntervalFromEnv() time.Duration {
	raw := os.Getenv("REMINDER_TICK_SECONDS")
	if raw == "" {
		return time.Duration(DefaultTickSeconds) * time.Second
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds <= 0 {
		return time.Duration(DefaultTickSeconds) * time.Second
	}
	return time.Duration(seconds) * time.Second
}

// NewHTTPTrigger returns a TriggerFunc that sends an HTTP POST to the target A2A endpoint.
func NewHTTPTrigger(client *http.Client, endpoint string) TriggerFunc {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, http.NoBody)
		if err != nil {
			return fmt.Errorf("create reminder trigger request: %w", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("execute reminder trigger request: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= http.StatusBadRequest {
			return fmt.Errorf("reminder trigger returned status %d", resp.StatusCode)
		}
		return nil
	}
}

// NewPoller creates a ReminderPoller with safe defaults.
func NewPoller(interval time.Duration, locker LockAcquirer, trigger TriggerFunc) *Poller {
	if interval <= 0 {
		interval = time.Duration(DefaultTickSeconds) * time.Second
	}
	lockTTL := interval - time.Second
	if lockTTL <= 0 {
		lockTTL = interval
	}
	return &Poller{
		interval: interval,
		lockKey:  DefaultLockKey,
		lockTTL:  lockTTL,
		locker:   locker,
		trigger:  trigger,
		logger:   log.Default(),
	}
}

// RunOnce attempts to acquire the distributed lock and execute one reminder tick.
func (p *Poller) RunOnce(ctx context.Context) error {
	if p.locker != nil {
		acquired, err := p.locker.Acquire(ctx, p.lockKey, p.lockTTL)
		if err != nil {
			return fmt.Errorf("acquire reminder lock: %w", err)
		}
		if !acquired {
			return nil
		}
	}
	if p.trigger == nil {
		return nil
	}
	if err := p.trigger(ctx); err != nil {
		return fmt.Errorf("trigger reminder scan: %w", err)
	}
	return nil
}

// Start runs the polling loop until ctx is canceled. Errors are logged and retried
// on the next tick without dead-lettering (SPEC-027 §3.1).
func (p *Poller) Start(ctx context.Context) {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.RunOnce(ctx); err != nil {
				p.logger.Printf("reminder poller tick error: %v", err)
			}
		}
	}
}
