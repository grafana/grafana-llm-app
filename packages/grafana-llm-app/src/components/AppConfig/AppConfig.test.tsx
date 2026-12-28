import { PluginType } from '@grafana/data';
import { openai } from '@grafana/llm';
import { getBackendSrv } from '@grafana/runtime';
import { render, screen } from '@testing-library/react';
import { testIds } from 'components/testIds';
import React from 'react';
import { of } from 'rxjs';
import {
  AppConfig,
  AppConfigProps,
  AppPluginSettings,
  migrateLegacyOpenAIModelMapping,
  updateAndSavePluginSettings,
} from './AppConfig';

jest.mock('@grafana/runtime', () => ({
  ...jest.requireActual('@grafana/runtime'),
  getBackendSrv: jest.fn(),
}));

describe('legacy OpenAI model mapping', () => {
  const legacy: AppPluginSettings = {
    provider: 'openai',
    models: {
      default: openai.Model.LARGE,
      mapping: { [openai.Model.BASE]: 'gpt-4.1-mini', [openai.Model.LARGE]: 'gpt-4.1' },
    },
  };

  test('upgrades the former default pair without mutating stored settings', () => {
    const migrated = migrateLegacyOpenAIModelMapping(legacy);
    expect(migrated.models).toEqual({
      default: openai.Model.LARGE,
      mappingVersion: 1,
      mapping: { [openai.Model.BASE]: 'gpt-6-luna', [openai.Model.LARGE]: 'gpt-6-luna' },
    });
    expect(legacy.models?.mapping[openai.Model.BASE]).toBe('gpt-4.1-mini');
    expect(migrateLegacyOpenAIModelMapping(migrated)).toBe(migrated);
    expect(
      migrateLegacyOpenAIModelMapping({ ...legacy, provider: undefined, openAI: { provider: 'openai' } }).models
    ).toEqual(migrated.models);
  });

  test.each<AppPluginSettings>([
    { ...legacy, provider: 'custom' },
    { ...legacy, provider: 'azure' },
    { ...legacy, provider: 'anthropic' },
    { ...legacy, openAI: { url: 'https://example.com' } },
    { ...legacy, openAI: { provider: 'azure' } },
    { ...legacy, models: { ...legacy.models!, mappingVersion: 1 } },
    { ...legacy, models: { mapping: { [openai.Model.BASE]: 'gpt-4.1-mini' } } },
    { ...legacy, models: { mapping: { [openai.Model.BASE]: 'gpt-4.1-mini', [openai.Model.LARGE]: 'custom' } } },
  ])('preserves customized or versioned mappings (%j)', (settings) => {
    expect(migrateLegacyOpenAIModelMapping(settings)).toBe(settings);
  });
});

describe('Components/AppConfig', () => {
  let props: AppConfigProps;

  beforeEach(() => {
    jest.resetAllMocks();

    props = {
      plugin: {
        meta: {
          id: 'sample-app',
          name: 'Sample App',
          type: PluginType.app,
          enabled: true,
          jsonData: {
            displayVectorStoreOptions: true,
            vector: {
              enabled: true,
              store: {
                type: 'qdrant',
              },
            },
          },
        },
      },
      query: {},
    } as unknown as AppConfigProps;
  });

  test('renders OpenAI configuration when provider is OpenAI', () => {
    const plugin = { meta: { ...props.plugin.meta, enabled: false, jsonData: { provider: 'openai' } } };

    // @ts-ignore - We don't need to provide `addConfigPage()` and `setChannelSupport()` for these tests
    render(<AppConfig plugin={plugin} query={props.query} />);

    expect(screen.queryByText('Use OpenAI-compatible API')).toBeInTheDocument();
    expect(screen.queryByTestId(testIds.appConfig.provider)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /save & test/i })).toBeInTheDocument();
  });

  test('renders Anthropic configuration when provider is Anthropic', () => {
    const plugin = { meta: { ...props.plugin.meta, enabled: false, jsonData: { provider: 'anthropic' } } };

    // @ts-ignore - We don't need to provide `addConfigPage()` and `setChannelSupport()` for these tests
    render(<AppConfig plugin={plugin} query={props.query} />);

    expect(screen.queryByText('Use Anthropic API')).toBeInTheDocument();
    expect(screen.queryByTestId(testIds.appConfig.anthropicUrl)).toBeInTheDocument();
    expect(screen.queryByTestId(testIds.appConfig.anthropicKey)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /save & test/i })).toBeInTheDocument();
  });

  test('sends only allowlisted fields to Grafana.com and the full settings to Grafana', async () => {
    const fetch = jest.fn().mockReturnValue(of({ ok: true, data: {} }));
    jest.mocked(getBackendSrv).mockReturnValue({ fetch } as unknown as ReturnType<typeof getBackendSrv>);

    const settings = {
      enabled: true,
      pinned: true,
      jsonData: {
        provider: 'openai' as const,
        disabled: false,
        models: { default: openai.Model.BASE, mappingVersion: 1, mapping: { [openai.Model.BASE]: 'gpt-4.1-mini' } },
        openAI: { url: 'https://api.openai.com' },
        enableGrafanaManagedLLM: true,
      },
      secureJsonData: {
        openAIKey: 'sk-new',
        anthropicKey: 'anthropic-secret',
      },
    };

    await updateAndSavePluginSettings('grafana-llm-app', true, settings);

    expect(fetch).toHaveBeenCalledTimes(2);
    expect(fetch).toHaveBeenNthCalledWith(1, {
      url: '/api/plugins/grafana-llm-app/resources/save-plugin-settings',
      method: 'POST',
      data: {
        jsonData: {
          provider: 'openai',
          disabled: false,
          models: { default: openai.Model.BASE, mappingVersion: 1, mapping: { [openai.Model.BASE]: 'gpt-4.1-mini' } },
        },
        secureJsonData: { openAIKey: 'sk-new' },
      },
    });
    expect(fetch).toHaveBeenNthCalledWith(2, {
      url: '/api/plugins/grafana-llm-app/settings',
      method: 'POST',
      data: settings,
    });
  });
});
