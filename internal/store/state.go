package store

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Alaxay8/routeflux/internal/domain"
)

// SaveState persists runtime state.
func (s *FileStore) SaveState(state domain.RuntimeState) error {
	state, err := s.pruneObsoleteMetrics(state)
	if err != nil {
		return err
	}
	state.SchemaVersion = domain.DefaultRuntimeState().SchemaVersion
	return AtomicWriteJSON(s.paths.StatePath, state)
}

// LoadState loads persisted runtime state or returns the default state.
func (s *FileStore) LoadState() (domain.RuntimeState, error) {
	defaults := domain.DefaultRuntimeState()
	data, err := os.ReadFile(s.paths.StatePath)
	if err != nil {
		if os.IsNotExist(err) {
			return defaults, nil
		}
		return domain.RuntimeState{}, err
	}

	state, err := decodeState(data, s.paths.StatePath)
	if err == nil {
		return s.pruneObsoleteMetrics(state)
	}
	if errors.Is(err, ErrUnsupportedStateSchema) {
		return domain.RuntimeState{}, err
	}
	if _, recoverErr := s.recoverCorruptJSON(s.paths.StatePath, defaults, err); recoverErr != nil {
		return domain.RuntimeState{}, fmt.Errorf("recover state: %w", recoverErr)
	}

	return defaults, nil
}

// Subscription refreshes can replace node IDs. Keep metrics only for the current
// inventory and the active node so historical IDs cannot exhaust router storage
// or make status responses exceed the RPC message limit.
func (s *FileStore) pruneObsoleteMetrics(state domain.RuntimeState) (domain.RuntimeState, error) {
	subscriptions, err := s.LoadSubscriptions()
	if err != nil {
		return domain.RuntimeState{}, fmt.Errorf("load subscriptions for state cleanup: %w", err)
	}
	health := make(map[string]domain.NodeHealth)
	refresh := make(map[string]time.Time)
	for _, sub := range subscriptions {
		if at, ok := state.LastRefreshAt[sub.ID]; ok {
			refresh[sub.ID] = at
		}
		for _, node := range sub.Nodes {
			if metric, ok := state.Health[node.ID]; ok {
				health[node.ID] = metric
			}
		}
	}
	if metric, ok := state.Health[state.ActiveNodeID]; ok {
		health[state.ActiveNodeID] = metric
	}
	state.Health = health
	state.LastRefreshAt = refresh
	return state, nil
}
