package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
)

type installStatsFile struct {
	Version int            `json:"version"`
	Counts  map[string]int `json:"counts"`
}

type installStats struct {
	mu     sync.Mutex
	path   string
	counts map[string]int
}

func newInstallStats(path string) *installStats {
	stats := &installStats{
		path:   path,
		counts: make(map[string]int),
	}
	if path == "" {
		return stats
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("读取安装统计失败: %v", err)
		}
		return stats
	}

	var stored installStatsFile
	if err := json.Unmarshal(data, &stored); err != nil {
		log.Printf("解析安装统计失败，将使用空统计: %v", err)
		return stats
	}
	for id, count := range stored.Counts {
		if id != "" && count > 0 {
			stats.counts[id] = count
		}
	}
	return stats
}

func defaultInstallStatsPath(publishDir string) string {
	configDir, err := os.UserConfigDir()
	if err != nil || configDir == "" {
		return ""
	}
	absolute, err := filepath.Abs(publishDir)
	if err != nil {
		absolute = filepath.Clean(publishDir)
	}
	sum := sha256.Sum256([]byte(filepath.Clean(absolute)))
	name := "install-stats-" + hex.EncodeToString(sum[:8]) + ".json"
	return filepath.Join(configDir, "ipa-publish", name)
}

func (s *installStats) Count(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[id]
}

func (s *installStats) Total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, count := range s.counts {
		total += count
	}
	return total
}

func (s *installStats) Increment(id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	previous := s.counts[id]
	s.counts[id] = previous + 1
	if err := s.saveLocked(); err != nil {
		if previous == 0 {
			delete(s.counts, id)
		} else {
			s.counts[id] = previous
		}
		return previous, err
	}
	return previous + 1, nil
}

func (s *installStats) saveLocked() error {
	if s.path == "" {
		return nil
	}

	data, err := json.MarshalIndent(installStatsFile{
		Version: 1,
		Counts:  s.counts,
	}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".install-stats-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	return nil
}
