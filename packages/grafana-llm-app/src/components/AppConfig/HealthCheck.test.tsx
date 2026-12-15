import { HealthStatus } from '@grafana/runtime';
import { render, screen } from '@testing-library/react';
import React from 'react';
import { ShowHealthCheckResult } from './HealthCheck';

test('shows the provider error when the health check returns no model results', () => {
  render(
    <ShowHealthCheckResult
      status={HealthStatus.OK}
      message=""
      details={{
        llmProvider: { configured: true, ok: false, error: 'LLM functionality is disabled', models: null },
        vector: { enabled: false, ok: false },
        version: '1.2.0',
      }}
    />
  );

  expect(screen.getByText('LLM functionality is disabled')).toBeInTheDocument();
  expect(screen.queryByText('Models')).not.toBeInTheDocument();
});

test('shows individual model results when the health check returns them', () => {
  render(
    <ShowHealthCheckResult
      status={HealthStatus.OK}
      message=""
      details={{
        llmProvider: {
          configured: true,
          ok: true,
          models: { base: { ok: true }, large: { ok: false, error: 'Model not found' } },
        },
        vector: { enabled: false, ok: false },
        version: '1.2.0',
      }}
    />
  );

  expect(screen.getByText('base: OK')).toBeInTheDocument();
  expect(screen.getByText('large: Error: Model not found')).toBeInTheDocument();
});
