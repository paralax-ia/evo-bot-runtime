package reminders

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type fakeLocker struct {
	acquired bool
	err      error
	calls    atomic.Int32
}

func (f *fakeLocker) Acquire(_ context.Context, _ string, _ time.Duration) (bool, error) {
	f.calls.Add(1)
	return f.acquired, f.err
}

func TestTickIntervalFromEnv(t *testing.T) {
	tests := []struct {
		name     string
		envValue string
		want     time.Duration
	}{
		{name: "unset uses default 300s", envValue: "", want: 300 * time.Second},
		{name: "valid custom interval", envValue: "120", want: 120 * time.Second},
		{name: "invalid string uses default", envValue: "abc", want: 300 * time.Second},
		{name: "non-positive uses default", envValue: "0", want: 300 * time.Second},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REMINDER_TICK_SECONDS", tc.envValue)
			if got := TickIntervalFromEnv(); got != tc.want {
				t.Fatalf("TickIntervalFromEnv() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPollerRunOnceDistributedLock(t *testing.T) {
	tests := []struct {
		name        string
		acquired    bool
		lockErr     error
		triggerErr  error
		wantTrigger bool
		wantErr     bool
	}{
		{
			name:        "lock acquired triggers scan",
			acquired:    true,
			wantTrigger: true,
		},
		{
			name:        "lock held by another replica skips scan",
			acquired:    false,
			wantTrigger: false,
		},
		{
			name:        "lock error returns error without triggering",
			lockErr:     errors.New("redis unavailable"),
			wantTrigger: false,
			wantErr:     true,
		},
		{
			name:        "trigger error is propagated",
			acquired:    true,
			triggerErr:  errors.New("agent unreachable"),
			wantTrigger: true,
			wantErr:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			locker := &fakeLocker{acquired: tc.acquired, err: tc.lockErr}
			triggered := false
			poller := NewPoller(10*time.Millisecond, locker, func(_ context.Context) error {
				triggered = true
				return tc.triggerErr
			})

			err := poller.RunOnce(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("RunOnce() error = %v, wantErr %v", err, tc.wantErr)
			}
			if triggered != tc.wantTrigger {
				t.Fatalf("triggered = %v, want %v", triggered, tc.wantTrigger)
			}
		})
	}
}

func TestPollerStartTicksUntilCanceled(t *testing.T) {
	locker := &fakeLocker{acquired: true}
	var count atomic.Int32
	poller := NewPoller(15*time.Millisecond, locker, func(_ context.Context) error {
		count.Add(1)
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Millisecond)
	defer cancel()

	poller.Start(ctx)

	if count.Load() < 2 {
		t.Fatalf("expected at least 2 ticks, got %d", count.Load())
	}
}
